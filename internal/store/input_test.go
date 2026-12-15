package store

import (
	"context"
	"errors"
	"testing"
)

func TestInputKeyCompletedResponseReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, other := conversation(t, s), conversation(t, s)
	if text, ok, err := s.CompletedResponse(ctx, "unknown"); err != nil || ok || text != "" {
		t.Fatalf("unknown = %q,%v,%v", text, ok, err)
	}
	run, err := s.StartRunWithInput(ctx, id, "once", nil, "slack-ledger:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.CompletedResponse(ctx, "slack-ledger:1"); err != nil || ok {
		t.Fatalf("running = %v,%v", ok, err)
	}
	duplicate, err := s.StartRunWithInput(ctx, other, "do not replay", nil, "slack-ledger:1")
	if duplicate != run || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("duplicate = %q,%v", duplicate, err)
	}
	if got := history(t, s, other); len(got) != 0 {
		t.Fatalf("duplicate input persisted: %#v", got)
	}
	execTestSQL(t, s, `CREATE TRIGGER reject_correlated_finish BEFORE UPDATE ON runs BEGIN SELECT RAISE(ABORT, 'injected finish failure'); END`)
	if err := s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "not committed"}); err == nil {
		t.Fatal("finish unexpectedly committed")
	}
	if got := history(t, s, id); len(got) != 1 {
		t.Fatalf("partial final persisted: %#v", got)
	}
	if _, ok, err := s.CompletedResponse(ctx, "slack-ledger:1"); err != nil || ok {
		t.Fatalf("failed finish = %v,%v", ok, err)
	}
	execTestSQL(t, s, "DROP TRIGGER reject_correlated_finish")
	if err := s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "authoritative answer"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	text, ok, err := reopened.CompletedResponse(ctx, "slack-ledger:1")
	if err != nil || !ok || text != "authoritative answer" {
		t.Fatalf("reopened response = %q,%v,%v", text, ok, err)
	}
	duplicate, err = reopened.StartRunWithInput(ctx, id, "do not replay", nil, "slack-ledger:1")
	if duplicate != run || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reopened duplicate = %q,%v", duplicate, err)
	}
	if got := history(t, reopened, id); len(got) != 2 {
		t.Fatalf("replayed history: %#v", got)
	}
	for range 2 {
		if _, err := reopened.StartRunWithInput(ctx, id, "uncorrelated", nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"failed", "cancelled", "interrupted", "completed"} {
		keyedRun, err := reopened.StartRunWithInput(ctx, id, "state check", nil, status)
		if err != nil {
			t.Fatal(err)
		}
		var final *Message
		if status != "completed" {
			final = &Message{Role: "assistant", Text: "must not deliver"}
		}
		if err := reopened.FinishRun(ctx, keyedRun, status, final); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := reopened.CompletedResponse(ctx, status); err != nil || ok {
			t.Fatalf("%s must not deliver: %v,%v", status, ok, err)
		}
	}
	emptyRun, err := reopened.StartRunWithInput(ctx, id, "empty answer", nil, "empty-final")
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.FinishRun(ctx, emptyRun, "completed", &Message{Role: "assistant"}); err != nil {
		t.Fatal(err)
	}
	if text, ok, err := reopened.CompletedResponse(ctx, "empty-final"); err != nil || !ok || text != "" {
		t.Fatalf("empty final = %q,%v,%v", text, ok, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := reopened.CompletedResponse(cancelled, "slack-ledger:1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
}

func TestInputCorrelationMigration(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRun(ctx, id, "old input")
	if err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, "DROP INDEX runs_input_key")
	execTestSQL(t, s, "DROP INDEX runs_resident_final")
	execTestSQL(t, s, "DROP INDEX runs_resident_local")
	execTestSQL(t, s, "ALTER TABLE runs DROP COLUMN final_message_id")
	execTestSQL(t, s, "ALTER TABLE runs DROP COLUMN input_key")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := runStatus(t, reopened, run); got != "running" {
		t.Fatalf("migration status = %s", got)
	}
	if got := history(t, reopened, id); len(got) != 1 {
		t.Fatalf("migration history = %#v", got)
	}
	if _, err := reopened.StartRunWithInput(ctx, id, "new input", nil, "after-upgrade"); err != nil {
		t.Fatal(err)
	}
}
