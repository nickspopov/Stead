package engine

import (
	"context"
	"errors"
	"log/slog"
	"math"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/store"
)

type residentPreparationKey struct{}

// isResidentPreparation reports a background fold preparation, which is not a
// turn: its calls are never billed to a goal.
func isResidentPreparation(ctx context.Context) bool {
	return ctx.Value(residentPreparationKey{}) != nil
}

// preemptPreparation cancels background preparation holding the gate of s.
func (e *Engine) preemptPreparation(s *session) {
	e.mu.Lock()
	if s.prep {
		s.cancel()
	}
	e.mu.Unlock()
}

// awaitGate takes the gate of s for foreground work. While it waits, a
// finishing run releases the gate instead of handing it to preparation.
func (e *Engine) awaitGate(ctx context.Context, s *session) error {
	e.mu.Lock()
	if s.prep {
		s.cancel()
	}
	s.waiting++
	e.mu.Unlock()
	defer func() { e.mu.Lock(); s.waiting--; e.mu.Unlock() }()
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handOffLocked passes the gate of s from a completed Resident run to
// background preparation unless the run was cancelled (Stop), the engine is
// closing, a stop is in progress or a caller waits for the gate. It requires
// e.mu and returns the preparation's start, nil when the run keeps the gate.
// Preparation uses the run's admitted model.
func (e *Engine) handOffLocked(run context.Context, id string, s *session, epoch int64, config Config) func() {
	if run.Err() != nil || e.closed || e.stopping[id] > 0 || s.waiting > 0 {
		return nil
	}
	ctx := context.WithValue(context.Background(), runConfigKey{}, runConfig{id, config})
	ctx, cancel := context.WithCancel(context.WithValue(ctx, residentPreparationKey{}, true))
	s.prep, s.cancel = true, cancel
	return func() { go e.prepareResident(ctx, cancel, id, s, epoch, config) }
}

// prepareResident owns the gate of s and releases it when done. It writes
// prepared folds only, until nothing closed is left to prepare; the first
// failure, cancellation or foreground caller ends it until the next completed run.
func (e *Engine) prepareResident(ctx context.Context, cancel context.CancelFunc, id string, s *session, epoch int64, config Config) {
	defer func() {
		cancel()
		e.mu.Lock()
		s.prep, s.cancel = false, nil
		e.mu.Unlock()
		<-s.gate
	}()
	calls, err := e.prepareFolds(ctx, id, epoch, config)
	if err == nil || ctx.Err() != nil {
		return
	}
	class := "host"
	if failure := (*contextmanager.SummaryFailure)(nil); errors.As(err, &failure) {
		class = failure.Class
		if class == "" {
			class = "provider"
		}
	}
	slog.Warn("resident fold preparation stopped", "conversation", id, "calls", calls, "failure", class)
}

func (e *Engine) prepareFolds(ctx context.Context, id string, epoch int64, config Config) (int, error) {
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return 0, err
	}
	if state.Mode != store.ResidentOn || state.Epoch != epoch {
		return 0, nil
	}
	// A selection changed during the run leaves folding to the next run's model.
	current, err := e.modelConfig(ctx, id)
	if err != nil {
		return 0, err
	}
	if current.Provider != config.Provider || current.Model != config.Model {
		return 0, nil
	}
	base, err := e.residentPrompt(ctx, id, config, state.Settings)
	if err != nil {
		return 0, err
	}
	return e.Context.PrepareWithSystem(ctx, id, state.Settings, epoch, math.MaxInt, base)
}
