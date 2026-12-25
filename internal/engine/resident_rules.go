package engine

import (
	"context"
	"errors"

	"github.com/nickspopov/stead/internal/store"
)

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
