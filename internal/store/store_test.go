package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func conversation(t *testing.T, s *Store) string {
	t.Helper()
	id, err := s.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func runStatus(t *testing.T, s *Store, id string) string {
	t.Helper()
	var status string
	if err := s.db.QueryRow("SELECT status FROM runs WHERE id = ?", id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func history(t *testing.T, s *Store, id string) []Message {
	t.Helper()
	messages, err := s.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

func execTestSQL(t *testing.T, s *Store, statement string) {
	t.Helper()
	if _, err := s.db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryAndRunsSurviveReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	other := conversation(t, s)
	run, err := s.StartRun(ctx, id, "calculate")
	if err != nil {
		t.Fatal(err)
	}
	want := []Message{
		{Role: "user", Text: "calculate"},
		{Role: "assistant", ToolCallID: "call-1", ToolName: "python_repl", Arguments: `{"code":"2+2"}`, ProviderData: json.RawMessage(`{"provider":"fixture","opaque":{"id":"native-call-1"}}`)},
		{Role: "tool", Text: "4", ToolCallID: "call-1", ToolName: "python_repl"},
		{Role: "assistant", Text: "Four."},
	}
	if got := runStatus(t, s, run); got != "running" {
		t.Fatalf("status = %s", got)
	}
	for _, m := range want[1:3] {
		if err := s.Append(ctx, id, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Append(ctx, other, Message{Role: "user", Text: "separate"}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(ctx, run, "completed", &want[3]); err != nil {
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
	got := history(t, reopened, id)
	for i := range got {
		if got[i].ID <= 0 {
			t.Fatal("missing stable message ID")
		}
		got[i].ID = 0
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("history = %#v, want %#v", got, want)
	}
	if got := runStatus(t, reopened, run); got != "completed" {
		t.Fatalf("status = %s", got)
	}
	if got := history(t, reopened, other); len(got) != 1 || got[0].Text != "separate" {
		t.Fatalf("other history = %#v", got)
	}
}

func TestStartAndFinishAreAtomicOnWriteFailure(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	execTestSQL(t, s, `CREATE TRIGGER reject_run BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT, 'injected run failure'); END`)
	if _, err := s.StartRun(ctx, id, "must roll back"); err == nil {
		t.Fatal("start succeeded")
	}
	if got := history(t, s, id); len(got) != 0 {
		t.Fatalf("partial start history: %#v", got)
	}
	execTestSQL(t, s, `DROP TRIGGER reject_run`)
	run, err := s.StartRun(ctx, id, "kept input")
	if err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, `CREATE TRIGGER reject_finish BEFORE UPDATE ON runs BEGIN SELECT RAISE(ABORT, 'injected finish failure'); END`)
	if err := s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "must roll back"}); err == nil {
		t.Fatal("finish succeeded")
	}
	if got := history(t, s, id); len(got) != 1 || got[0].Text != "kept input" {
		t.Fatalf("partial finish history: %#v", got)
	}
	if got := runStatus(t, s, run); got != "running" {
		t.Fatalf("status = %s", got)
	}
	execTestSQL(t, s, `DROP TRIGGER reject_finish`)
	if err := s.FinishRun(ctx, run, "failed", nil); err != nil {
		t.Fatal(err)
	}
	if got := runStatus(t, s, run); got != "failed" {
		t.Fatalf("status = %s", got)
	}
}

func TestValidationAndCancelledContext(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	if _, err := s.Messages(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("messages: %v", err)
	}
	if err := s.Append(ctx, "missing", Message{Role: "user"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("append: %v", err)
	}
	if _, err := s.StartRun(ctx, "missing", "input"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("start: %v", err)
	}
	if err := s.FinishRun(ctx, "missing", "failed", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finish: %v", err)
	}
	if err := s.Append(ctx, id, Message{Role: "system"}); err == nil {
		t.Fatal("invalid role accepted")
	}
	run, err := s.StartRun(ctx, id, "input")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(ctx, run, "running", nil); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("status: %v", err)
	}
	if err := s.FinishRun(ctx, run, "completed", &Message{Role: "tool"}); err == nil {
		t.Fatal("non-assistant final accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.CreateConversation(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("create canceled: %v", err)
	}
	if _, err := s.StartRun(cancelled, id, "not committed"); !errors.Is(err, context.Canceled) {
		t.Fatalf("start canceled: %v", err)
	}
	if err := s.Append(cancelled, id, Message{Role: "user", Text: "not committed"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("append canceled: %v", err)
	}
	if err := s.FinishRun(cancelled, run, "completed", &Message{Role: "assistant", Text: "not committed"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("finish canceled: %v", err)
	}
	if got := runStatus(t, s, run); got != "running" {
		t.Fatalf("status = %s", got)
	}
	if err := s.FinishRun(ctx, run, "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(ctx, run, "completed", nil); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("repeat finish: %v", err)
	}
	if got := history(t, s, id); len(got) != 1 {
		t.Fatalf("unexpected history: %#v", got)
	}
}

func TestRecoveryMarksOnlyRunningRowsWithoutReplay(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	states := map[string]string{}
	for _, status := range []string{"completed", "failed", "cancelled", "interrupted", "running", "running"} {
		run, err := s.StartRun(ctx, id, status)
		if err != nil {
			t.Fatal(err)
		}
		if status != "running" {
			if err := s.FinishRun(ctx, run, status, nil); err != nil {
				t.Fatal(err)
			}
		}
		states[run] = status
	}
	before := history(t, s, id)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	n, err := reopened.RecoverInterrupted(ctx)
	if err != nil || n != 2 {
		t.Fatalf("recovery = %d, %v", n, err)
	}
	for run, want := range states {
		if want == "running" {
			want = "interrupted"
		}
		if got := runStatus(t, reopened, run); got != want {
			t.Fatalf("run %s status = %s, want %s", run, got, want)
		}
	}
	if got := history(t, reopened, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("recovery changed messages: %#v", got)
	}
	if n, err := reopened.RecoverInterrupted(ctx); err != nil || n != 0 {
		t.Fatalf("second recovery = %d, %v", n, err)
	}
}

func TestReadOnlyWriteFailuresAreVisible(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRun(ctx, id, "persisted")
	if err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, "PRAGMA query_only=ON")
	if _, err := s.CreateConversation(ctx); err == nil {
		t.Fatal("read-only create succeeded")
	}
	if _, err := s.StartRun(ctx, id, "not persisted"); err == nil {
		t.Fatal("read-only start succeeded")
	}
	if err := s.Append(ctx, id, Message{Role: "assistant", Text: "not persisted"}); err == nil {
		t.Fatal("read-only append succeeded")
	}
	if err := s.FinishRun(ctx, run, "completed", nil); err == nil {
		t.Fatal("read-only finish succeeded")
	}
	if _, err := s.RecoverInterrupted(ctx); err == nil {
		t.Fatal("read-only recovery succeeded")
	}
	if got := history(t, s, id); len(got) != 1 {
		t.Fatalf("history = %#v", got)
	}
	if got := runStatus(t, s, run); got != "running" {
		t.Fatalf("status = %s", got)
	}
}

func TestConcurrentAppendsPreserveAllMessages(t *testing.T) {
	s, _ := openTestStore(t)
	id := conversation(t, s)
	const count = 24
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Append(context.Background(), id, Message{Role: "user", Text: fmt.Sprint(i)})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, m := range history(t, s, id) {
		if seen[m.Text] {
			t.Fatalf("duplicate message %q", m.Text)
		}
		seen[m.Text] = true
	}
	if len(seen) != count {
		t.Fatalf("got %d messages", len(seen))
	}
}

func TestOpenErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.sqlite")
	if err := os.WriteFile(path, []byte("not a SQLite database"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", path, filepath.Join(t.TempDir(), "missing", "db.sqlite")} {
		s, err := Open(bad)
		if err == nil {
			s.Close()
			t.Fatalf("opened invalid path %q", bad)
		}
	}
}
