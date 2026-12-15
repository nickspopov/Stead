package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/store"
)

// residentStopFixture is a Resident in Stopping with an active goal.
func residentStopFixture(t *testing.T) (*Engine, string) {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Harness: h}
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view, err := h.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = view.GoalCreate(ctx, "synthetic goal", 0, true); err != nil {
		t.Fatal(err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	return e, id
}

func residentStopState(t *testing.T, e *Engine, id string) (int64, string) {
	t.Helper()
	generation, err := e.ProcessGeneration(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.Store.GetState(t.Context(), continualKey("goal", id))
	if err != nil {
		t.Fatal(err)
	}
	return generation, string(raw)
}

func TestResidentStopAllowedWhileStopping(t *testing.T) {
	e, id := residentStopFixture(t)
	before, _ := residentStopState(t, e, id)
	if _, _, err := e.StopConversation(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	if after, goal := residentStopState(t, e, id); after != before+1 || goal == "" {
		t.Fatalf("explicit stop during Stopping had no effect: %d -> %d, goal %q", before, after, goal)
	}
}

func TestResidentStopRefusedWhileOff(t *testing.T) {
	e, id := residentStopFixture(t)
	if err := e.FinishResidentStop(t.Context(), id, 1); err != nil {
		t.Fatal(err)
	}
	generation, goal := residentStopState(t, e, id)
	if _, _, err := e.StopConversation(t.Context(), id, ""); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if _, _, _, err := e.StopSubtree(t.Context(), id); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if after, afterGoal := residentStopState(t, e, id); after != generation || afterGoal != goal {
		t.Fatalf("Off mutated: generation %d -> %d, goal %q -> %q", generation, after, goal, afterGoal)
	}
}

// A stop queued behind FinishResidentStop must see the Off it publishes.
func TestResidentStopQueuedBehindFinishIsRefused(t *testing.T) {
	for _, subtree := range []bool{false, true} {
		e, id := residentStopFixture(t)
		ctx := t.Context()
		s := e.get(id)
		s.eventMu.Lock()
		done := make(chan error, 1)
		go func() {
			var err error
			if subtree {
				_, _, _, err = e.StopSubtree(context.Background(), id)
			} else {
				_, _, err = e.StopConversation(context.Background(), id, "")
			}
			done <- err
		}()
		for deadline := time.Now().Add(5 * time.Second); ; {
			e.mu.Lock()
			queued := e.stopping[id] > 0
			e.mu.Unlock()
			if queued {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("stop did not start")
			}
			time.Sleep(time.Millisecond)
		}
		// What FinishResidentStop does while it holds eventMu.
		if err := e.advanceProcessGeneration(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.TransitionResident(ctx, id, 1, store.ResidentStopping, store.ResidentOff); err != nil {
			t.Fatal(err)
		}
		generation, goal := residentStopState(t, e, id)
		s.eventMu.Unlock()
		if err := <-done; !errors.Is(err, ErrResidentOff) {
			t.Fatalf("subtree=%v: %v", subtree, err)
		}
		if after, afterGoal := residentStopState(t, e, id); after != generation || afterGoal != goal {
			t.Fatalf("subtree=%v: Off mutated: generation %d -> %d, goal %q -> %q", subtree, generation, after, goal, afterGoal)
		}
	}
}

func TestResumeGoalWorkRefusedUnlessResidentOn(t *testing.T) {
	e, id := residentStopFixture(t)
	for _, finish := range []bool{false, true} {
		if finish {
			if err := e.FinishResidentStop(t.Context(), id, 1); err != nil {
				t.Fatal(err)
			}
		}
		_, goal := residentStopState(t, e, id)
		if err := e.ResumeGoalWork(t.Context(), id); !errors.Is(err, ErrResidentOff) {
			t.Fatal(err)
		}
		if _, after := residentStopState(t, e, id); after != goal {
			t.Fatalf("resume intent written: %q -> %q", goal, after)
		}
	}
}

func TestResidentOffWaitsForHostStopReceipt(t *testing.T) {
	e, id := residentStopFixture(t)
	ctx := t.Context()
	release, err := e.AdmitHostStop(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.FinishResidentStop(ctx, id, 1) }()
	reviewWait(t, func() bool { return len(e.get(id).gate) == 1 })
	if err = e.Cancel(id); err != nil {
		release()
		t.Fatal(err)
	}
	state, err := e.Store.Resident(ctx, id)
	release()
	if err != nil || state.Mode != store.ResidentStopping {
		t.Fatal(state, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = e.AdmitHostStop(ctx, id); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
}
