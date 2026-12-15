package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
)

// cellReply answers a foreground run with one Python cell, then with text.
func cellReply(code string) func(context.Context) (provider.Result, error) {
	var calls atomic.Int32
	return func(context.Context) (provider.Result, error) {
		if calls.Add(1) > 1 {
			return provider.Result{Text: "done"}, nil
		}
		args, _ := json.Marshal(map[string]string{"code": code})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: args}}}, nil
	}
}

func lastToolResult(t *testing.T, e *Engine, id string) kernel.Result {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "tool" {
			var result kernel.Result
			if err = json.Unmarshal([]byte(messages[i].Text), &result); err != nil {
				t.Fatal(err)
			}
			return result
		}
	}
	t.Fatal("no tool result")
	return kernel.Result{}
}

// At one kernel slot, a Resident whose kernel is idle while background
// preparation holds its gate gives the slot to another chat without waiting
// for or cancelling the preparation, and gets its data back afterwards.
func TestRealKernelPreparationLendsIdleKernelSlot(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := newPrepFixture(t)
	f.e.Config.Python, f.e.Config.KernelScript, f.e.Config.MaxKernels = python, script, 1
	lifecycleCell(t, ctx, f.e, f.id, "value = 42")
	started, cancelled := make(chan struct{}, 8), make(chan error, 8)
	f.set(blockingSummary(started, cancelled), nil)
	if _, err = f.e.Respond(ctx, f.id, "first"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("no preparation: %v", f.log)
	}
	if state := f.e.KernelState(f.id); state.State != "idle" {
		t.Fatalf("preparing Resident kernel state %q", state.State)
	}

	other, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.reply = cellReply("other = 1")
	f.mu.Unlock()
	within(t, "other chat's cell", func() error { _, err := f.e.Respond(ctx, other, "other"); return err })
	if result := lastToolResult(t, f.e, other); result.Error != "" {
		t.Fatalf("other chat's cell: %+v", result)
	}
	if f.e.KernelState(f.id).State != "absent" || f.e.KernelState(other).State != "idle" {
		t.Fatalf("kernels: resident %q, other %q", f.e.KernelState(f.id).State, f.e.KernelState(other).State)
	}
	select {
	case err := <-cancelled:
		t.Fatalf("eviction ended preparation: %v", err)
	default:
	}
	if s := f.e.get(f.id); !s.prep {
		t.Fatal("preparation no longer holds the Resident gate")
	}

	f.mu.Lock()
	f.reply = cellReply("assert value == 42")
	f.mu.Unlock()
	within(t, "Resident input", func() error { _, err := f.e.Respond(ctx, f.id, "second"); return err })
	if err := <-cancelled; !errors.Is(err, context.Canceled) {
		t.Fatalf("preparation ended with %v", err)
	}
	if result := lastToolResult(t, f.e, f.id); result.Error != "" {
		t.Fatalf("Resident lost its data: %+v", result)
	}
}

// An eviction without the gate never detaches a kernel once preparation has
// released it; the namespace stays live and usable.
func TestRealKernelEvictionUnderPreparationStopsWhenPreparationEnds(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	lifecycleCell(t, ctx, e, "resident", "value = 42")
	lifecycleAge(e, "resident", 2*time.Minute)
	s := e.get("resident")
	s.gate <- struct{}{}
	e.mu.Lock()
	s.prep = true
	e.mu.Unlock()
	if state := e.KernelState("resident"); state.State != "idle" {
		t.Fatalf("preparing kernel state %q", state.State)
	}
	e.kernelMu.Lock()
	id, victim, gated := e.idleKernelLocked(time.Time{}, nil)
	if id != "resident" || gated {
		e.kernelMu.Unlock()
		t.Fatalf("victim %q gated %v", id, gated)
	}
	e.mu.Lock()
	s.prep = false
	e.mu.Unlock()
	err := e.evictKernelLocked(ctx, id, victim, "capacity", false)
	e.kernelMu.Unlock()
	<-s.gate
	if !errors.Is(err, errPreparationEnded) || !lifecycleResident(e, "resident") {
		t.Fatalf("eviction after preparation ended: %v", err)
	}
	lifecycleCell(t, ctx, e, "resident", "assert value == 42")
	lifecycleAge(e, "resident", 2*time.Minute)

	s.gate <- struct{}{}
	e.mu.Lock()
	s.prep = true
	e.mu.Unlock()
	count, err := e.EvictIdleKernels(ctx)
	e.mu.Lock()
	s.prep = false
	e.mu.Unlock()
	<-s.gate
	if err != nil || count != 1 || lifecycleResident(e, "resident") {
		t.Fatalf("idle eviction under preparation: %d %v", count, err)
	}
	lifecycleCell(t, ctx, e, "resident", "assert value == 42")
}
