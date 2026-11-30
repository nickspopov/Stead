package engine

import (
	"context"
	"errors"
	"time"
)

// ErrStaleRun rejects a stop whose expected run is no longer the active run.
var ErrStaleRun = errors.New("engine: expected run is not the active run")

// ErrStopping refuses a blocking run admission while StopConversation runs.
var ErrStopping = errors.New("engine: conversation stop in progress; retry")

// StopConversation is Cancel fenced by an optional expected run. Under one
// e.mu section it checks the latest run, fences new admissions of this
// conversation (respondAdmitted refuses while fenced), and
// cancels the active run. A run holds the gate from before its row exists until
// after it finishes, so a running latest row always owns the s.cancel seen here,
// and no successor can register s.cancel until Cancel's effects are complete.
// Work queued before the stop is in Cancel's scope; a fenced task admission is
// requeued, never run. A stale expectation has no side effects.
func (e *Engine) StopConversation(ctx context.Context, id, expectedRun string) (runID string, active bool, err error) {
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
	return runID, active, e.Cancel(id)
}

// KernelState is a nonblocking observation. It never starts a kernel or waits
// for a conversation gate or kernel lifecycle work.
type KernelState struct {
	// State is absent (no live kernel; a checkpoint may exist), idle, busy (a run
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
	if len(s.gate) > 0 {
		state.State = "busy"
	}
	return state
}
