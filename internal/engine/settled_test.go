package engine

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/tasks"
)

func settlementEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "ok"}, nil
	}))
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	if err = queue.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shells.Close() })
	e.Tasks, e.Processes = queue, shells
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	return e, id
}

// A shell started right after the process read, while the other stores are
// read, must not yield a settled answer from that stale read.
func TestSettlementRetriesAnObservationThatRacedWithACommit(t *testing.T) {
	ctx := context.Background()
	e, id := settlementEngine(t)
	if s, err := e.Settlement(ctx, id, nil); err != nil || len(s.Reasons) != 0 {
		t.Fatalf("idle: %v %v", s.Reasons, err)
	}
	started := false
	afterProcessRead = func() {
		if !started {
			started = true
			if _, err := e.Processes.Start(ctx, id, "sleep 30", processes.Options{}); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { afterProcessRead = nil; e.Processes.CancelOwner(ctx, id) })
	s, err := e.Settlement(ctx, id, nil)
	if err != nil || !slices.Equal(s.Reasons, []string{"shells"}) {
		t.Fatalf("reasons %v %v, want shells", s.Reasons, err)
	}
}

func TestStopSubtreeStopsWorkingDescendantsAndKeepsFinishedOnes(t *testing.T) {
	ctx := context.Background()
	e, id := settlementEngine(t)
	middle, err := e.Tasks.Spawn(ctx, id, "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		agent, err := e.Tasks.Observe(ctx, id, middle.ID)
		if err == nil && agent.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("middle never completed", agent.Status, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	ordinary, err := e.Processes.Start(ctx, middle.ID, "sleep 30", processes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	persistent, err := e.Processes.Start(ctx, middle.ID, "sleep 30", processes.Options{Persistent: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Processes.Kill(ctx, middle.ID, persistent.ID, 0) })
	if _, _, _, err = e.StopSubtree(ctx, id); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.Processes.Poll(ctx, middle.ID, ordinary.ID); h.Running {
		t.Fatal("ordinary shell of a finished subagent survived the stop")
	}
	if h, _ := e.Processes.Poll(ctx, middle.ID, persistent.ID); !h.Running {
		t.Fatal("persistent shell stopped")
	}
	if agent, err := e.Tasks.Observe(ctx, id, middle.ID); err != nil || agent.Status != "completed" {
		t.Fatalf("finished subagent changed: %v %v", agent.Status, err)
	}
	if s, err := e.Settlement(ctx, id, nil); err != nil || len(s.Reasons) != 0 {
		t.Fatalf("after stop: %v %v", s.Reasons, err)
	}
}

func TestSettlementIsInconclusiveWhileStoresKeepChanging(t *testing.T) {
	ctx := context.Background()
	e, id := settlementEngine(t)
	n := 0
	afterProcessRead = func() {
		n++
		if err := e.Store.PutState(ctx, "test/noise", []byte(strconv.Itoa(n))); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterProcessRead = nil })
	if s, err := e.Settlement(ctx, id, nil); err != nil || !slices.Equal(s.Reasons, []string{"changing"}) || n != settlementAttempts {
		t.Fatalf("reasons %v after %d observations: %v", s.Reasons, n, err)
	}
}
