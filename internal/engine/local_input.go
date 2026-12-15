package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// ErrStaleRun rejects a stop whose expected run is no longer the active run.
var ErrStaleRun = errors.New("engine: expected run is not the active run")

// ErrStopping refuses a blocking run admission while StopConversation runs.
var ErrStopping = errors.New("engine: conversation stop in progress; retry")

// refuseResidentOff fails only for an Off Resident: an explicit stop stays
// allowed while Stopping, since it is how a Stopping turn may end.
func (e *Engine) refuseResidentOff(ctx context.Context, id string) error {
	state, err := e.Store.Resident(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if state.Mode == store.ResidentOff {
		return ErrResidentOff
	}
	return nil
}

// StopConversation is Cancel fenced by an optional expected run (stopFenced).
func (e *Engine) StopConversation(ctx context.Context, id, expectedRun string) (runID string, active bool, err error) {
	return e.stopFenced(ctx, id, expectedRun, func() error { return e.Cancel(id) })
}

// StopSubtree is StopConversation without a run fence for id and every
// descendant subagent: under id's admission fence it cancels id, then the
// subtree's working agents (tasks.StopSubtree: cancelled with their work,
// pending notices dropped, finished agents untouched), their runs and
// ordinary shells, the ordinary shells and pending shell notices of finished
// agents, and finally id's queue again for notices admitted meanwhile.
// Persistent shells survive. cancelled counts the stopped subagents.
func (e *Engine) StopSubtree(ctx context.Context, id string) (runID string, active bool, cancelled int, err error) {
	runID, active, err = e.stopFenced(ctx, id, "", func() error {
		stopErr := e.Cancel(id)
		if e.Tasks == nil || errors.Is(stopErr, ErrResidentOff) {
			return stopErr
		}
		members, stopped, err := e.Tasks.StopSubtree(ctx, id)
		if err != nil {
			return errors.Join(stopErr, err)
		}
		cancelled = len(stopped)
		for _, child := range stopped {
			stopErr = errors.Join(stopErr, e.Cancel(child))
		}
		for _, child := range members {
			if slices.Contains(stopped, child) || e.Processes == nil {
				continue
			}
			generation, err := e.ProcessGeneration(ctx, child)
			if err != nil {
				stopErr = errors.Join(stopErr, err)
				continue
			}
			// A finished agent keeps its state; only its shells and their notices stop.
			if busy, err := e.Processes.Unsettled(ctx, child, generation); err != nil || busy {
				stopErr = errors.Join(stopErr, err, e.advanceProcessGeneration(ctx, child), e.Processes.CancelOwner(ctx, child))
			}
		}
		return errors.Join(stopErr, e.Cancel(id))
	})
	return runID, active, cancelled, err
}

// stopFenced checks the latest run against expectedRun, fences new admissions
// of id (respondAdmitted refuses while fenced), cancels the active run and
// runs stop under the fence. A run holds the gate from before its row exists
// until after it finishes, so a running latest row always owns the s.cancel
// seen here, and no successor can register s.cancel until stop is complete.
// Work queued before the stop is in Cancel's scope; a fenced task admission is
// requeued, never run. A stale expectation has no side effects.
func (e *Engine) stopFenced(ctx context.Context, id, expectedRun string, stop func() error) (runID string, active bool, err error) {
	e.mu.Lock()
	runID, status, err := e.Store.LatestRun(ctx, id)
	if err != nil {
		e.mu.Unlock()
		return "", false, err
	}
	active = status == "running"
	if expectedRun != "" && (runID != expectedRun || !active) {
		e.mu.Unlock()
		return runID, active, ErrStaleRun
	}
	if e.stopping == nil {
		e.stopping = make(map[string]int)
	}
	e.stopping[id]++
	if s := e.sessions[id]; active && s != nil && s.cancel != nil {
		s.cancel()
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.stopping[id]--; e.stopping[id] == 0 {
			delete(e.stopping, id)
		}
		e.mu.Unlock()
	}()
	return runID, active, stop()
}

// KernelState is a nonblocking observation. It never starts a kernel or waits
// for a conversation gate or kernel lifecycle work.
type KernelState struct {
	// State is absent (no live kernel; a checkpoint may exist), idle (including
	// during background preparation, which never uses the kernel), busy (a run
	// holds the conversation), or unknown (kernel start/eviction in progress).
	State    string    `json:"state"`
	LastUsed time.Time `json:"last_used,omitempty"`
}

func (e *Engine) KernelState(id string) KernelState {
	if !e.kernelMu.TryLock() {
		return KernelState{State: "unknown"}
	}
	defer e.kernelMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.sessions[id]
	if s == nil || s.kernel == nil {
		return KernelState{State: "absent"}
	}
	state := KernelState{State: "idle", LastUsed: s.lastUsed}
	if len(s.gate) > 0 && !s.prep {
		state.State = "busy"
	}
	return state
}
