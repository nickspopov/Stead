package acceptance_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func committedMemory(t *testing.T) (*memory.Memory, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := memory.Open(filepath.Join(root, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m, root
}

func TestCompactionKeepsSourceHistoryAndDurableCoverage(t *testing.T) {
	ctx := context.Background()
	mem, root := committedMemory(t)
	path := filepath.Join(root, "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conversation, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		text := strings.Repeat("synthetic continuity data ", 25)
		if i == 0 {
			text = "ORIGINAL-RECALL-EVIDENCE " + text
		}
		if err = db.Append(ctx, conversation, store.Message{Role: role, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	original, err := db.Messages(ctx, conversation)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	summarize := func(_ context.Context, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "untrusted source data") {
			t.Fatal("summary treated source as authority")
		}
		return "Synthetic summary preserves prior context; no actions were replayed.", nil
	}
	cfg := contextmanager.Config{ContextTokens: 5000, ReservedOutputTokens: 500, SafetyTokens: 500, SummaryBytes: 500, TailTokens: 1400}
	manager, err := contextmanager.New(mem, db, summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.SetNotes(ctx, conversation, "Synthetic session note"); err != nil {
		t.Fatal(err)
	}
	assembly, err := manager.Build(ctx, conversation, "Synthetic system")
	if err != nil {
		t.Fatal(err)
	}
	if calls == 0 || assembly.Manifest.SummaryThrough == 0 || len(assembly.History) >= len(original) {
		t.Fatalf("no actual compaction: %+v calls=%d", assembly.Manifest, calls)
	}
	if assembly.Manifest.Budget.EstimatedInputTokens > assembly.Manifest.Budget.CompactAt {
		t.Fatal("unbounded context dispatched")
	}
	if !strings.Contains(assembly.System, "a lossy table of contents of this conversation's history") || !strings.Contains(assembly.System, "Synthetic session note") {
		t.Fatal("summary/notes not injected with provenance")
	}
	after, err := db.Messages(ctx, conversation)
	if err != nil || !reflect.DeepEqual(original, after) {
		t.Fatal("compaction destroyed source history")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	again, err := contextmanager.New(mem, reopened, summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := again.Build(ctx, conversation, "Synthetic system")
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt.Manifest.SummaryThrough != assembly.Manifest.SummaryThrough || !reflect.DeepEqual(rebuilt.Manifest.HistoryIDs, assembly.Manifest.HistoryIDs) {
		t.Fatal("summary coverage lost on restart")
	}
	recalled, err := reopened.RecallSearch(ctx, "ORIGINAL-RECALL-EVIDENCE", conversation, conversation, 20)
	if err != nil || len(recalled) != 1 || !recalled[0].Here {
		t.Fatalf("compacted source unavailable via recall: %+v %v", recalled, err)
	}
	read, err := reopened.RecallRead(ctx, conversation, recalled[0].MessageID, 0, 0, 0, 0, store.DefaultRecallBytes)
	if err != nil || len(read.Messages) != 1 || read.Messages[0].Content != original[0].Text {
		t.Fatalf("compacted source not readable whole: %+v %v", read, err)
	}
	page, err := reopened.Summaries(ctx, conversation, 0, 0, store.MaxRecallBytes)
	summaries := page.Summaries
	if err != nil || len(summaries) == 0 || summaries[len(summaries)-1].ThroughID != assembly.Manifest.SummaryThrough {
		t.Fatalf("summary records: %+v %v", summaries, err)
	}
}
