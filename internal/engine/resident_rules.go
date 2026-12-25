package engine

import (
	"context"
	"errors"

	"github.com/nickspopov/stead/internal/store"
)

// refuseResidentOff fails only for an Off Resident: an explicit stop stays
// allowed while Stopping, since it is how a Stopping turn may end. Kept
// separate from ResidentEpoch, which also refuses Stopping.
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

// ResidentEpoch refuses both Off and Stopping Residents so no new work starts
// while draining; kept separate from refuseResidentOff, which lets Stopping be
// stopped.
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

// RequireResidentEpoch is ErrResidentOff unless Resident id is On at epoch.
func (e *Engine) RequireResidentEpoch(ctx context.Context, id string, epoch int64) error {
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	if state.Mode != store.ResidentOn || state.Epoch != epoch {
		return ErrResidentOff
	}
	return nil
}

func (e *Engine) foldsOwnContext(ctx context.Context, id string) (bool, error) {
	return e.Store.IsResident(ctx, id)
}

func (e *Engine) reflectsOnlyOnRequest(ctx context.Context, id string) (bool, error) {
	return e.Store.IsResident(ctx, id)
}

func (e *Engine) silentHeartbeat(ctx context.Context, id string) (bool, error) {
	return e.Store.IsResident(ctx, id)
}

func (e *Engine) editsAgreement(ctx context.Context, id string) (attached bool, allowed bool, err error) {
	resident, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	state, err := e.Store.Resident(ctx, resident)
	if err != nil {
		return false, false, err
	}
	if !state.Settings.Agreement {
		return false, false, nil
	}
	return true, id == resident && state.Mode == store.ResidentOn, nil
}
