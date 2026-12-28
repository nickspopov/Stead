package tasks

import (
	"context"
	"errors"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

type storingEngine struct {
	*receiptEngine
	stored map[string]bool
	abort  context.CancelFunc // ends the host while the engine prepares the run
}

func (e *storingEngine) RespondInput(ctx context.Context, conv, key, text string) (string, error) {
	if e.abort != nil {
		e.abort()
		return "", context.Canceled
	}
	return e.receiptEngine.RespondInput(ctx, conv, key, text)
}

func (e *storingEngine) failLookups(fail bool) {
	e.receiptEngine.mu.Lock()
	defer e.receiptEngine.mu.Unlock()
	e.lookupFailure = fail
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

// RunInputKey: no run of the fake absorbs another input.
func (e *storingEngine) RunInputKey(context.Context, string) (string, error) { return "", nil }

func openStoring(t *testing.T) (*Service, *storingEngine) {
	t.Helper()
	e := &storingEngine{receiptEngine: newReceiptEngine(t), stored: map[string]bool{}}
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
	if status, _ := unstoredRow(t, s, w.id); status != "cancelled" || e.count() != 0 {
		t.Fatalf("status %s, runs %d", status, e.count())
	}
}

func claimOne(t *testing.T, s *Service) work {
	t.Helper()
	w, err := s.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// Clean shutdowns before the input is stored keep it, however many there are,
// also when the receipt cannot be read or the queue cannot be written.
func TestShutdownBeforeTheInputIsStoredKeepsIt(t *testing.T) {
	for _, test := range []struct {
		name                       string
		early, unreadable, blocked bool
		status                     string
	}{
		{name: "engine", status: "pending"},
		{name: "before the engine", early: true, status: "pending"},
		{name: "engine, receipt unreadable", unreadable: true, status: "running"},
		{name: "before the engine, receipt unreadable", early: true, unreadable: true, status: "running"},
		{name: "queue not writable", blocked: true, status: "running"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, e := openStoring(t)
			if _, err := s.Enqueue(context.Background(), "root", "k", "kept", store.Source{Kind: "owner", Via: "local"}); err != nil {
				t.Fatal(err)
			}
			rounds := 2
			if test.status == "running" {
				rounds = 1 // the start after it spends the one retry
			}
			for range rounds {
				w := claimOne(t, s)
				ctx, stop := context.WithCancel(context.Background())
				e.abort = stop
				if test.early {
					stop()
				}
				e.failLookups(test.unreadable)
				if test.blocked {
					if _, err := s.db.Exec(`CREATE TRIGGER block BEFORE UPDATE ON work WHEN NEW.status='pending' BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
						t.Fatal(err)
					}
				}
				s.execute(ctx, w)
				stop()
				if status, text := unstoredRow(t, s, w.id); status != test.status || text != "" {
					t.Fatalf("status %s, error %q", status, text)
				}
				if test.blocked {
					if _, err := s.db.Exec(`DROP TRIGGER block`); err != nil {
						t.Fatal(err)
					}
				}
				s = reopen(t, s)
			}
			e.abort = nil
			e.failLookups(false)
			start(t, s)
			eventually(t, func() bool { return e.count() == 1 })
		})
	}
}

// A receipt that could not be read while the host ran is read at the start.
func TestUnknownReceiptIsRequeuedWhenTheInputWasNeverStored(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "kept", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	w := claimOne(t, s)
	if err := s.deferReceipt(ctx, w, errors.New("unreadable")); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	start(t, s)
	eventually(t, func() bool { return e.count() == 1 })
}

func TestInterruptedWorkOfAnEarlierReleaseStaysInterrupted(t *testing.T) {
	ctx := context.Background()
	s, e := openStoring(t)
	if _, err := s.Enqueue(ctx, "root", "k", "old", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	w := claimOne(t, s)
	if _, err := s.db.Exec(`UPDATE work SET status='interrupted' WHERE id=?`, w.id); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	start(t, s)
	if status, _ := unstoredRow(t, s, w.id); status != "interrupted" || e.count() != 0 {
		t.Fatalf("status %s, runs %d", status, e.count())
	}
}
