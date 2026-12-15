package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

var ErrResidentOff = fmt.Errorf("resident is off or stopping; history is read-only: %w", tasks.ErrFenced)

var errBeforeResidentOn = fmt.Errorf("job occurrence scheduled before the resident turned on: %w", tasks.ErrFenced)

func (e *Engine) ResidentEpoch(ctx context.Context, id string) (int64, error) {
	return e.ResidentEpochAt(ctx, id, 0)
}

// ResidentEpochAt is tasks.Config.ResidentEpoch. It may run inside a task
// transaction; never call back into tasks.
func (e *Engine) ResidentEpochAt(ctx context.Context, id string, scheduledNS int64) (int64, error) {
	state, err := e.Store.Resident(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if state.Mode != store.ResidentOn {
		return 0, ErrResidentOff
	}
	if scheduledNS != 0 && scheduledNS < state.OnSinceNS {
		return 0, errBeforeResidentOn
	}
	return state.Epoch, nil
}

func (e *Engine) requireResidentEpoch(ctx context.Context, id string, epoch int64) error {
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Mode != store.ResidentOn || state.Epoch != epoch {
		return ErrResidentOff
	}
	return nil
}

// AdmitHostStop keeps the host's stop marker, cancellation and receipt on
// the same side of the Off transition. A stop never waits for the run gate.
func (e *Engine) AdmitHostStop(ctx context.Context, id string) (func(), error) {
	resident, err := e.Store.IsResident(ctx, id)
	if err != nil {
		return nil, err
	}
	if !resident {
		return func() {}, nil
	}
	s := e.get(id)
	s.stopMu.Lock()
	if err := e.refuseResidentOff(ctx, id); err != nil {
		s.stopMu.Unlock()
		return nil, err
	}
	return s.stopMu.Unlock, nil
}

// BeginResidentStop closes intake before waiting for a turn. In particular a
// tool can request this transition without waiting on its own conversation gate.
func (e *Engine) BeginResidentStop(ctx context.Context, id string, epoch int64) error {
	return e.Store.TransitionResident(ctx, id, epoch, store.ResidentOn, store.ResidentStopping)
}

// FinishResidentStop runs outside the turn. Errors leave the durable fence in
// place; restart completes the drain before workers or traffic are admitted.
func (e *Engine) FinishResidentStop(ctx context.Context, id string, epoch int64) error {
	s := e.get(id)
	select {
	case s.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.gate }()
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Epoch != epoch || state.Mode != store.ResidentStopping {
		return store.ErrInvalidState
	}
	if e.Tasks != nil {
		if err = e.Tasks.FenceConversation(ctx, id); err != nil {
			return err
		}
	}
	// Detach any manual reflection before Off. Its child retains its own
	// history but cannot later advance this root's cursor or occupy the
	// profile-wide slot. Stopping already prevents another manual launch.
	if err = e.detachResidentReflection(ctx, id); err != nil {
		return err
	}
	if err = e.advanceProcessGeneration(ctx, id); err != nil {
		return err
	}
	if err = e.closeKernel(s); err != nil {
		return err
	}
	return e.Store.TransitionResident(ctx, id, epoch, store.ResidentStopping, store.ResidentOff)
}

func (e *Engine) RecoverResident(ctx context.Context) error {
	id, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Mode == store.ResidentStopping {
		return e.FinishResidentStop(ctx, id, state.Epoch)
	}
	return nil
}

func (e *Engine) StartResident(ctx context.Context, id string, epoch int64) error {
	s := e.get(id)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Epoch != epoch || state.Mode != store.ResidentOff {
		return store.ErrInvalidState
	}
	if e.Tasks != nil {
		if err = e.Tasks.FenceConversation(ctx, id); err != nil {
			return err
		}
	}
	return e.Store.TransitionResident(ctx, id, epoch, store.ResidentOff, store.ResidentOn)
}
