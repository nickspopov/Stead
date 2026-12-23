package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	imagepkg "image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type reviewProvider func(context.Context, provider.Request) (provider.Result, error)

func (p reviewProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	return p(ctx, r)
}
func reviewCell(id, code string) provider.ToolCall {
	args, _ := json.Marshal(map[string]string{"code": code})
	return provider.ToolCall{ID: id, Name: "python_repl", Arguments: args}
}
func reviewEngine(t *testing.T, p provider.Client) (*Engine, string) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: p, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test", System: "review"}}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, id
}
func reviewWait(t *testing.T, condition func() bool) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-timer.C:
			t.Fatal("condition not reached")
		case <-tick.C:
		}
	}
}

func TestReviewDeferredReadPinnedToRequestRevision(t *testing.T) {
	ctx := context.Background()
	var mem *memory.Memory
	calls := 0
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			if err := mem.Write(ctx, "deferred/detail.md", "new revision", "concurrent update"); err != nil {
				t.Fatal(err)
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("read-old", `import stead; print(stead.call("memory.read", path="deferred/detail.md"))`)}}, nil
		}
		last := r.Messages[len(r.Messages)-1]
		var output kernel.Result
		if err := json.Unmarshal([]byte(last.Text), &output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.Stdout, "original revision") || strings.Contains(output.Stdout, "new revision") {
			t.Errorf("deferred memory mixed request revisions: stdout=%q error=%q", output.Stdout, output.Error)
		}
		return provider.Result{Text: "done"}, nil
	})
	e, id := reviewEngine(t, p)
	var err error
	mem, err = memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "deferred/detail.md", "original revision", "initial"); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "read the deferred file"); err != nil {
		t.Fatal(err)
	}
}

func TestReviewInvalidCheckpointNeverBypassesRestoreOnNextRun(t *testing.T) {
	ctx := context.Background()
	calls := 0
	p := reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		if calls <= 2 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("bad-state-"+string(rune('0'+calls)), `print("ran fresh despite corrupt checkpoint")`)}}, nil
		}
		return provider.Result{Text: "done"}, nil
	})
	e, id := reviewEngine(t, p)
	if err := e.Store.PutState(ctx, "kernel/"+id, json.RawMessage(`{"version":99,"variables":{},"omitted":[]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "first"); err == nil {
		t.Fatal("invalid checkpoint unexpectedly accepted")
	}
	if _, err := e.Respond(ctx, id, "second"); err == nil {
		t.Fatal("invalid persisted checkpoint was silently bypassed on second run")
	}
}

func TestReviewCheckpointRestoresAcrossEngineRestartWithoutReplay(t *testing.T) {
	ctx := context.Background()
	calls := 0
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		switch calls {
		case 1:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("save-data", `answer = {"value":42}; print(answer["value"])`)}}, nil
		case 3:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("read-data", `print(answer["value"])`)}}, nil
		case 4:
			var output kernel.Result
			if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(output.Stdout) != "42" || output.Error != "" {
				t.Errorf("checkpoint not restored: %#v", output)
			}
		}
		return provider.Result{Text: "42"}, nil
	})
	e, id := reviewEngine(t, p)
	if _, err := e.Respond(ctx, id, "save"); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Provider: p, Config: e.Config}
	defer restarted.Close()
	if _, err := restarted.Respond(ctx, id, "read"); err != nil {
		t.Fatal(err)
	}
}

func TestReviewCancellationRepairsWholePendingBatchWithoutReplay(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	started := filepath.Join(directory, "started")
	forbidden := filepath.Join(directory, "must-not-run")
	calls := 0
	var resumed provider.Request
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			first := `from pathlib import Path; import asyncio; Path(` + strconvQuote(started) + `).write_text("started"); await asyncio.Event().wait()`
			second := `from pathlib import Path; Path(` + strconvQuote(forbidden) + `).write_text("bad")`
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("pending-a", first), reviewCell("pending-b", second)}}, nil
		}
		resumed = r
		return provider.Result{Text: "no replay"}, nil
	})
	e, id := reviewEngine(t, p)
	done := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, id, "two effects"); done <- err }()
	reviewWait(t, func() bool { _, err := os.Stat(started); return err == nil })
	before, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, m := range before {
		if m.Role == "assistant" && m.ToolCallID != "" {
			count++
		}
	}
	if count != 2 {
		t.Errorf("whole tool batch was not persisted before execution: %d", count)
	}
	if err = e.Cancel(id); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel error %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not stop Python")
	}
	if _, err = e.Respond(ctx, id, "continue"); err != nil {
		t.Fatal(err)
	}
	repairs := 0
	for _, m := range resumed.Messages {
		if m.Role == "tool" && strings.Contains(m.Text, "Effects may have occurred") {
			repairs++
		}
	}
	if repairs != 2 {
		t.Errorf("missing explicit uncertainty results: %d", repairs)
	}
	if _, err = os.Stat(forbidden); !os.IsNotExist(err) {
		t.Fatalf("pending effect replayed: %v", err)
	}
}
func strconvQuote(text string) string { encoded, _ := json.Marshal(text); return string(encoded) }

type reviewTaskEngine struct {
	engine *Engine
	called chan struct{}
}

func (r reviewTaskEngine) StartConversation(ctx context.Context) (string, error) {
	return r.engine.StartConversation(ctx)
}
func (r reviewTaskEngine) Cancel(id string) error { return r.engine.Cancel(id) }
func (r reviewTaskEngine) Respond(ctx context.Context, id, text string) (string, error) {
	close(r.called)
	return r.engine.Respond(ctx, id, text)
}

func TestReviewTaskStopDoesNotWaitForUnrelatedForegroundConversationLock(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	p := reviewProvider(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
		once.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		case <-release:
			return provider.Result{Text: "finished"}, nil
		}
	})
	e, id := reviewEngine(t, p)
	foregroundDone := make(chan error, 1)
	go func() { _, err := e.Respond(context.Background(), id, "foreground"); foregroundDone <- err }()
	<-entered
	var service *tasks.Service
	defer func() {
		close(release)
		<-foregroundDone
		if service != nil {
			_ = service.Close()
		}
	}()
	taskEntered := make(chan struct{})
	var err error
	service, err = tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: reviewTaskEngine{e, taskEntered}, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	job, err := service.Schedule(context.Background(), tasks.JobSpec{Name: "same conversation", Prompt: "heartbeat", ConversationID: id, Destination: id, Timezone: "UTC", At: time.Now().Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	reviewWait(t, func() bool {
		items, readErr := service.Occurrences(context.Background(), job.ID)
		return readErr == nil && len(items) > 0 && items[0].Status == "running"
	})
	<-taskEntered
	stopCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err = service.Stop(stopCtx)
	if err != nil {
		t.Errorf("task shutdown blocked on unrelated foreground lock: %v", err)
	}
}

func TestReviewAttachmentsPersistThroughContextAndUnavailableSourceIsVisible(t *testing.T) {
	ctx := context.Background()
	var received provider.Request
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		received = r
		return provider.Result{Text: "received"}, nil
	})
	e, id := reviewEngine(t, p)
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	image := filepath.Join(directory, "one.png")
	text := filepath.Join(directory, "one.txt")
	var imageData bytes.Buffer
	if err = png.Encode(&imageData, imagepkg.NewRGBA(imagepkg.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(image, imageData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(text, []byte("untrusted document text"), 0600); err != nil {
		t.Fatal(err)
	}
	attachments := []slack.Attachment{{Name: "one.png", MIME: "image/png", Path: image}, {Name: "one.txt", MIME: "text/plain", Path: text}, {Name: "missing.pdf", Error: "download failed"}}
	if _, err = e.RespondWithAttachments(ctx, id, "review sources", attachments); err != nil {
		t.Fatal(err)
	}
	last := received.Messages[len(received.Messages)-1]
	if len(last.Images) == 0 || strings.Contains(last.Text, "untrusted document text") || !strings.Contains(last.Text, `[Attachment "one.txt" MIME="text/plain" bytes=23 staged_path="`+text+`"]`) || !strings.Contains(last.Text, `[Attachment "one.png" MIME="image/png"`) || !strings.Contains(last.Text, "Attachment unavailable: missing.pdf") {
		t.Fatalf("attachment context missing: %#v", last)
	}
	history, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if string(history[0].Images) != string(last.Images) {
		t.Fatal("image not durably admitted with user message")
	}
}

func TestReviewReconciliationOnlyRepairsCurrentlyPendingCallOnce(t *testing.T) {
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "done"}, nil
	}))
	history := []store.Message{
		{Role: "user", Text: "previous turn"},
		{Role: "assistant", ToolCallID: "reused", ToolName: "python_repl", Arguments: `{"code":"42"}`},
		{Role: "tool", ToolCallID: "reused", ToolName: "python_repl", Text: `{"value":"42"}`},
		{Role: "assistant", Text: "done"},
		{Role: "user", Text: "interrupted turn"},
		{Role: "assistant", ToolCallID: "reused", ToolName: "python_repl", Arguments: `{"code":"99"}`},
	}
	if _, err := e.Store.AppendBatch(context.Background(), id, history); err != nil {
		t.Fatal(err)
	}
	if err := e.reconcileTools(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	repaired, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(repaired) != len(history)+1 {
		t.Fatalf("one unresolved call got %d uncertainty results", len(repaired)-len(history))
	}
}

func TestReviewTaskRecoveryAfterEngineCommitBeforeWorkOutboxNeverReexecutes(t *testing.T) {
	ctx := context.Background()
	providerCalled := false
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		providerCalled = true
		return provider.Result{Text: "must not replay"}, nil
	}))
	// Crash image: the engine stored the input and ended the run, but the task
	// process died before recording its own result/outbox acknowledgement.
	run, err := e.Store.StartRunWithInput(ctx, id, "original admission", nil, "task:crashed-work")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.FinishRun(ctx, run, "failed", &store.Message{Role: "assistant", Text: "durable engine final"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	delivered := make(chan tasks.Delivery, 2)
	service, err := tasks.Open(tasks.Config{Path: path, Engine: e, Workers: 1, PollInterval: time.Millisecond, Deliver: func(_ context.Context, d tasks.Delivery) error { delivered <- d; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO work(id,conversation_id,job_id,prompt,status,scheduled_ns,created_ns,destination) VALUES('crashed-work',?,'crashed-job','original admission','running',1,1,?)`, id, id)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case notice := <-delivered:
		if notice.ID != "crashed-work" || !strings.Contains(notice.Error, "effects may have occurred") {
			t.Fatalf("missing durable uncertain result: %#v", notice)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interrupted work did not get durable delivery")
	}
	reviewWait(t, func() bool {
		occ, readErr := service.Occurrences(ctx, "crashed-job")
		return readErr == nil && len(occ) == 1 && occ[0].Status == "interrupted" && occ[0].DeliveryStatus == "delivered"
	})
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if providerCalled {
		t.Fatal("crash gap caused automatic model/external effect replay")
	}
	history, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[1].Text != "durable engine final" {
		t.Fatalf("source answer lost: %#v", history)
	}
}

func TestReviewSameCellWriteIsReadAndNextRequestAdvances(t *testing.T) {
	ctx := context.Background()
	calls := 0
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		switch calls {
		case 1:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("write-and-read", `import stead
stead.call("memory.read", path="deferred/pinned.md")
stead.call("memory.write", path="deferred/pinned.md", content="written-new", message="write in current cell")
print("READ=" + stead.call("memory.read", path="deferred/pinned.md"))
print("SEARCH=" + str(stead.call("memory.search", query="written-new")))`)}}, nil
		case 2:
			var output kernel.Result
			if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.Stdout, "READ=written-new") || !strings.Contains(output.Stdout, "'Path': 'deferred/pinned.md'") {
				t.Errorf("same-cell reads miss the cell's own write: %#v", output)
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("read-new", `print(stead.call("memory.read", path="deferred/pinned.md")); print(stead.call("memory.search", query="written-new"))`)}}, nil
		case 3:
			var output kernel.Result
			if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.Stdout, "written-new") || strings.Contains(output.Stdout, "original-old") {
				t.Errorf("next request read used stale handler: %#v", output)
			}
		}
		return provider.Result{Text: "done"}, nil
	})
	e, id := reviewEngine(t, p)
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "deferred/pinned.md", "original-old", "seed"); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "update, inspect, inspect after next request"); err != nil {
		t.Fatal(err)
	}
}
