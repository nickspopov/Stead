package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

var ErrResidentOff = fmt.Errorf("resident is off or stopping; history is read-only: %w", tasks.ErrFenced)

// ErrResidentRoutingBackup is a failed Slack routing backup at Off; the
// Resident stays On.
var ErrResidentRoutingBackup = errors.New("resident stop: Slack routing backup failed; the Resident stays on")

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
// Slack routing is cleared in the same transition; when it was set, its
// backup is written first and a failure leaves the Resident On. Stop attempts
// are serialized from the read to the commit, so a losing attempt cannot
// replace the winner's backup of the same epoch; the drain is not covered.
func (e *Engine) BeginResidentStop(ctx context.Context, id string, epoch int64) error {
	e.residentStopMu.Lock()
	defer e.residentStopMu.Unlock()
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	residentStopRead()
	var backup *store.ResidentRoutingBackup
	if state.Mode == store.ResidentOn && state.Epoch == epoch && state.Settings.Slack != (store.ResidentSlack{}) {
		path, err := e.writeResidentRoutingBackup(id, epoch, state.Settings.Slack)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrResidentRoutingBackup, err)
		}
		backup = &store.ResidentRoutingBackup{Conversation: id, Epoch: epoch, Path: path}
	}
	if err = e.Store.BeginResidentStop(ctx, id, epoch, state.Settings.Slack, backup); err != nil {
		return err
	}
	for _, cancel := range e.residentVoice[id] {
		cancel()
	}
	delete(e.residentVoice, id)
	e.ObserveResidentChanged(ctx, id)
	return nil
}

// FinishResidentStop runs outside the turn. Errors leave the durable fence in
// place; restart completes the drain before workers or traffic are admitted.
func (e *Engine) FinishResidentStop(ctx context.Context, id string, epoch int64) error {
	s := e.get(id)
	if err := e.awaitGate(ctx, s); err != nil {
		return err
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
	if err = e.Store.TransitionResident(ctx, id, epoch, store.ResidentOff, store.ResidentOn); err != nil {
		return err
	}
	e.ObserveResidentChanged(ctx, id)
	return nil
}
