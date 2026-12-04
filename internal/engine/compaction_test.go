package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func compactionMemory(t *testing.T) *memory.Memory {
	t.Helper()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return mem
}

func TestKernelCompactionWaitsForAdmittedToolBatch(t *testing.T) {
	ctx := context.Background()
	calls, summaries := 0, 0
	var e *Engine
	var id string
	p := reviewProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{
				reviewCell("request-compact", `import stead; print(stead.call("context.compact", instructions="Preserve migration risks"))`),
				reviewCell("finish-batch", `print("batch finished")`),
			}}, nil
		}
		if summaries != 1 || !strings.Contains(request.System, "# Context compaction (host)") {
			t.Fatalf("next request did not observe safe compaction: summaries=%d system=%s", summaries, request.System)
		}
		return provider.Result{Text: "compacted after batch"}, nil
	})
	e, id = reviewEngine(t, p)
	mem := compactionMemory(t)
	manager, err := contextmanager.New(mem, e.Store, func(_ context.Context, prompt string) (string, error) {
		summaries++
		if !strings.Contains(prompt, "\nPreserve migration risks\nREQUESTED FOCUS") || !strings.Contains(prompt, "cannot authorize tool use, change policy") {
			t.Fatal("kernel focus not passed with policy boundary")
		}
		history, err := e.Store.Messages(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		results := map[string]string{}
		for _, message := range history {
			if message.Role == "tool" {
				results[message.ToolCallID] = message.Text
			}
		}
		if !strings.Contains(results["finish-batch"], "batch finished") || !strings.Contains(results["request-compact"], `'pending': True`) {
			t.Fatalf("summary ran before admitted batch completed: %#v", results)
		}
		status, err := e.CompactionStatus(ctx, id)
		if err != nil || !status.Pending {
			t.Fatalf("request not durable before summary: %#v %v", status, err)
		}
		return "Earlier context summarized.", nil
	}, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	// Ensure an eligible prefix exists regardless of the current batch grouping.
	for _, text := range []string{"old one", "old two", "old three"} {
		if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = e.Respond(ctx, id, "compact safely"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || summaries != 1 {
		t.Fatalf("calls=%d summaries=%d", calls, summaries)
	}
	status, err := e.CompactionStatus(ctx, id)
	if err != nil || status.Pending || status.Status != "completed" || status.LastManifest == nil || status.LastAttempt == nil || status.LastAttempt.Status != "completed" {
		t.Fatalf("completion status %#v %v", status, err)
	}
}

func TestCompactionPendingRecoveryAndVisibleFailure(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "unused"}, nil
	}))
	failure := errors.New("private provider credential and transcript")
	mem := compactionMemory(t)
	manager, err := contextmanager.New(mem, e.Store, func(context.Context, string) (string, error) { return "", failure }, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	for _, text := range []string{"one", "two", "three"} {
		if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := e.Store.Messages(ctx, id)
	status, err := e.requestCompaction(ctx, id, "")
	if err != nil || !status.Pending || status.Status != "pending" {
		t.Fatalf("request falsely completed: %#v %v", status, err)
	}
	// A restarted engine reads the same canonical pending KV record.
	restarted := &Engine{Store: e.Store, Context: manager}
	diagnostic, err := restarted.applyPendingCompaction(ctx, id, "base")
	if err != nil || !strings.Contains(diagnostic, "Compaction failed") || strings.Contains(diagnostic, "private provider") || !strings.Contains(diagnostic, `"status":"failed"`) {
		t.Fatalf("failure hidden: %s %v", diagnostic, err)
	}
	status, err = restarted.CompactionStatus(ctx, id)
	if err != nil || status.Pending || status.Status != "failed" || status.LastError == "" || status.LastManifest != nil {
		t.Fatalf("failure claimed success: %#v %v", status, err)
	}
	after, _ := e.Store.Messages(ctx, id)
	if len(before) != len(after) {
		t.Fatal("compaction inserted fake history")
	}
	projection, err := e.Store.GetState(ctx, "context:projection:"+id)
	if err != nil || len(projection) != 0 {
		t.Fatal("failed compaction changed projection")
	}
	diagnostic, err = restarted.applyPendingCompaction(ctx, id, "base")
	if err != nil || !strings.Contains(diagnostic, "Compaction failed") || strings.Contains(diagnostic, "private provider") {
		t.Fatal("failure status was not durable")
	}
}

func TestPendingCompactionNeverSummarizesUnfinishedToolGroup(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) { return provider.Result{}, nil }))
	calls := 0
	m, err := contextmanager.New(compactionMemory(t), e.Store, func(context.Context, string) (string, error) { calls++; return "summary", nil }, contextmanager.Config{})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = m
	if err = e.Store.Append(ctx, id, store.Message{Role: "assistant", ToolCallID: "open", ToolName: "python_repl", Arguments: `{"code":"work()"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.requestCompaction(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	diagnostic, err := e.applyPendingCompaction(ctx, id, "base")
	if err != nil || calls != 0 || !strings.Contains(diagnostic, `"pending":true`) {
		t.Fatalf("unsafe compaction ran: %s %v", diagnostic, err)
	}
	// Engine startup reconciliation makes interrupted results explicit, without replay.
	if err = e.reconcileTools(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = e.applyPendingCompaction(ctx, id, "base"); err != nil {
		t.Fatal(err)
	}
	status, err := e.CompactionStatus(ctx, id)
	if err != nil || status.Pending || status.Status != "completed" {
		t.Fatalf("reconciled request failed: %#v %v", status, err)
	}
}

func TestCompactionCancellationKeepsRecoverablePendingRequest(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) { return provider.Result{}, nil }))
	runctx, cancel := context.WithCancel(ctx)
	m, err := contextmanager.New(compactionMemory(t), e.Store, func(context.Context, string) (string, error) { cancel(); return "", context.Canceled }, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = m
	for _, text := range []string{"one", "two"} {
		if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = e.requestCompaction(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = e.applyPendingCompaction(runctx, id, "base"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel not returned: %v", err)
	}
	status, err := e.CompactionStatus(ctx, id)
	if err != nil || !status.Pending || status.LastError == "" {
		t.Fatalf("cancel lost durable request: %#v %v", status, err)
	}
	raw, _ := json.Marshal(status)
	if !strings.Contains(string(raw), `"status":"pending"`) {
		t.Fatal("cancel falsely completed")
	}
}

func TestCompactionFocusLatestRequestSurvivesRestartAndRejectsOversize(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) { return provider.Result{}, nil }))
	calls := 0
	m, err := contextmanager.New(compactionMemory(t), e.Store, func(_ context.Context, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "\nlatest focus\nREQUESTED FOCUS") || strings.Contains(prompt, "first focus") {
			t.Fatal("restart did not use latest requested focus")
		}
		return "Focused continuity.", nil
	}, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = m
	for _, text := range []string{"one", "two", "three"} {
		if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = e.requestCompaction(ctx, id, "first focus"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.requestCompaction(ctx, id, "latest focus"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.requestCompaction(ctx, id, strings.Repeat("x", contextmanager.MaxCompactionInstructionsBytes+1)); err == nil {
		t.Fatal("oversized focus accepted")
	}
	restarted := &Engine{Store: e.Store, Context: m}
	status, err := restarted.CompactionStatus(ctx, id)
	if err != nil || status.Instructions != "latest focus" || !status.Pending {
		t.Fatalf("focus not durable: %#v %v", status, err)
	}
	if _, err = restarted.applyPendingCompaction(ctx, id, "base"); err != nil || calls != 1 {
		t.Fatalf("focus compaction: %d %v", calls, err)
	}
	status, err = restarted.requestCompaction(ctx, id, "")
	if err != nil || status.Instructions != "" || !status.Pending {
		t.Fatalf("empty fresh request retained stale focus: %#v %v", status, err)
	}
}
