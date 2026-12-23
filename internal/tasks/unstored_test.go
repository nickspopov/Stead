package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// storingEngine also answers whether an input was stored.
type storingEngine struct {
	*receiptEngine
	stored map[string]bool
}

func (e *storingEngine) InputReceipt(ctx context.Context, key string) (string, string, error) {
	answer, done, err := e.CompletedResponse(ctx, key)
	if err != nil || done {
		return "completed", answer, err
	}
	if e.stored[key] {
		return "cancelled", "", nil
	}
	return "unknown", "", nil
}

func openStoring(t *testing.T) (*Service, *storingEngine) {
	t.Helper()
	e := &storingEngine{newReceiptEngine(t), map[string]bool{}}
	s := openReceiptTasks(t, e.receiptEngine, nil)
	s.cfg.Engine = e
	return s, e
}

func reopen(t *testing.T, s *Service) *Service {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	return next
}

func unstoredRow(t *testing.T, s *Service, id string) (status, text string) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT status,error FROM work WHERE id=?`, id).Scan(&status, &text); err != nil {
		t.Fatal(err)
	}
	return
}

func TestInputClaimedButNotStoredRunsAfterRestartInItsPlace(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	for _, text := range []string{"first", "second"} {
		if _, err := s.Enqueue(ctx, "root", text, text, store.Source{Kind: "owner", Via: "local"}); err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.claim(ctx)
	if err != nil || w.prompt != "first" {
		t.Fatalf("claimed %+v %v", w, err)
	}
	s = reopen(t, s)
	start(t, s)
	eventually(t, func() bool { return e.count() == 2 })
	eventually(t, func() bool { status, text := unstoredRow(t, s, w.id); return status == "completed" && text == "" })
	e.receiptEngine.mu.Lock()
	defer e.receiptEngine.mu.Unlock()
	if len(e.keys) != 2 || e.keys[0] != "task:"+w.id {
		t.Fatalf("order %v, want %s first", e.keys, w.id)
	}
}

func TestStoredInputIsNotRepeatedAfterRestart(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "once", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.stored["task:"+w.id] = true
	s = reopen(t, s)
	start(t, s)
	time.Sleep(50 * time.Millisecond)
	if status, _ := unstoredRow(t, s, w.id); status != "interrupted" || e.count() != 0 {
		t.Fatalf("status %s, runs %d", status, e.count())
	}
}

func TestUnstoredInputIsRequeuedOnlyOnce(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "ends the host", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	var id string
	for range 2 {
		w, err := s.claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		id = w.id
		s = reopen(t, s)
		if err = s.recoverExecutions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if status, _ := unstoredRow(t, s, id); status != "running" {
		t.Fatalf("second requeue: %s", status)
	}
	start(t, s)
	time.Sleep(50 * time.Millisecond)
	if status, _ := unstoredRow(t, s, id); status != "interrupted" || e.count() != 0 {
		t.Fatalf("status %s, runs %d", status, e.count())
	}
}

func TestStoppedInputIsNotRequeuedAfterRestart(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "stopped", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE work SET status='cancelling' WHERE id=?`, w.id); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	start(t, s)
	time.Sleep(50 * time.Millisecond)
	if status, _ := unstoredRow(t, s, w.id); status != "cancelled" || e.count() != 0 {
		t.Fatalf("status %s, runs %d", status, e.count())
	}
}

// A clean shutdown can also fall between the claim and the stored input.
func TestShutdownBeforeTheInputIsStoredKeepsIt(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "kept", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	s.execute(ctx, w)
	if status, _ := unstoredRow(t, s, w.id); status != "pending" {
		t.Fatalf("status %s", status)
	}
	s = reopen(t, s)
	start(t, s)
	eventually(t, func() bool { return e.count() == 1 })
}
