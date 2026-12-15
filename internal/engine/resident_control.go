package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nickspopov/stead/internal/store"
)

// residentControl owns the one goroutine that finishes a Resident stop
// outside the turn that requested it.
type residentControl struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	closed  bool
	running bool
	// err is the last finish failure at errEpoch; an Off request retries it.
	err      error
	errEpoch int64
}

// ResidentControlRequest asks the owner's transition of Resident ID seen at
// Epoch: Mode off (Confirm required) or on.
type ResidentControlRequest struct {
	ID      string
	Epoch   int64
	Mode    string
	Confirm bool
}

// ResidentControlStatus reports the Resident's mode and epoch. Finishing is
// true while this process drains a stop; Error, set after a failed drain of
// the current Stopping epoch, is a fixed text without the cause.
type ResidentControlStatus struct {
	ID        string `json:"id"`
	Mode      string `json:"mode"`
	Epoch     int64  `json:"epoch"`
	Finishing bool   `json:"finishing"`
	Error     string `json:"error,omitempty"`
}

const residentFinishFailed = "the stop could not finish; request Off again to retry"

// ResidentControl applies the owner's On or Off. Off closes intake at once and
// returns Stopping; the drain to Off continues in the background.
func (e *Engine) ResidentControl(ctx context.Context, req ResidentControlRequest) (ResidentControlStatus, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentControlStatus{}, err
	}
	if req.ID != id {
		return ResidentControlStatus{}, fmt.Errorf("resident control: %q is not the Resident: %w", req.ID, store.ErrInvalidState)
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return ResidentControlStatus{}, err
	}
	stale := fmt.Errorf("resident control: the Resident is %s at epoch %d, not as expected at epoch %d: %w", state.Mode, state.Epoch, req.Epoch, store.ErrInvalidState)
	switch req.Mode {
	case store.ResidentOff:
		if !req.Confirm {
			return ResidentControlStatus{}, fmt.Errorf("resident control: turning off needs explicit confirmation: %w", store.ErrInvalidState)
		}
		switch {
		case state.Epoch != req.Epoch:
			return ResidentControlStatus{}, stale
		case state.Mode == store.ResidentOn:
			if err = e.BeginResidentStop(ctx, id, req.Epoch); err != nil {
				return ResidentControlStatus{}, err
			}
		case state.Mode != store.ResidentStopping:
			return ResidentControlStatus{}, stale
		}
		e.finishResidentStopAsync(id, req.Epoch)
	case store.ResidentOn:
		if state.Mode != store.ResidentOff || state.Epoch != req.Epoch {
			return ResidentControlStatus{}, stale
		}
		if err = e.StartResident(ctx, id, req.Epoch); err != nil {
			return ResidentControlStatus{}, err
		}
	default:
		return ResidentControlStatus{}, fmt.Errorf("resident control: mode must be on or off: %w", store.ErrInvalidState)
	}
	return e.ResidentControlStatus(ctx)
}

// ResidentControlStatus returns the Resident's lifecycle status.
func (e *Engine) ResidentControlStatus(ctx context.Context) (ResidentControlStatus, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentControlStatus{}, err
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return ResidentControlStatus{}, err
	}
	return e.residentStatus(id, state), nil
}

func (e *Engine) residentStatus(id string, state store.ResidentState) ResidentControlStatus {
	status := ResidentControlStatus{ID: id, Mode: state.Mode, Epoch: state.Epoch}
	c := &e.residentControl
	c.mu.Lock()
	defer c.mu.Unlock()
	status.Finishing = state.Mode == store.ResidentStopping && c.running
	if state.Mode == store.ResidentStopping && c.err != nil && c.errEpoch == state.Epoch {
		status.Error = residentFinishFailed
	}
	return status
}

// residentTurnOffCall is resident.turn_off: the Resident's own Off from its
// running cell. It never waits for its own turn, which ends at the next step.
func (e *Engine) residentTurnOffCall(ctx context.Context, caller string, args json.RawMessage) (json.RawMessage, error) {
	if err := strictHarnessJSON(args, &struct{}{}); err != nil {
		return nil, argumentError{err}
	}
	state, _, err := e.residentCell(ctx, caller, "resident.turn_off")
	if err != nil {
		return nil, err
	}
	if err = e.BeginResidentStop(ctx, caller, state.Epoch); err != nil {
		return nil, err
	}
	e.finishResidentStopAsync(caller, state.Epoch)
	status, err := e.ResidentControlStatus(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(status)
}

// finishResidentStopAsync drains the stop of id at epoch unless a drain is
// already running or the engine is closing; restart recovery finishes what
// Close interrupts.
func (e *Engine) finishResidentStopAsync(id string, epoch int64) {
	c := &e.residentControl
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.running {
		return
	}
	if c.ctx == nil {
		c.ctx, c.cancel = context.WithCancel(context.Background())
	}
	c.running, c.err = true, nil
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		err := e.FinishResidentStop(c.ctx, id, epoch)
		c.mu.Lock()
		c.running, c.err, c.errEpoch = false, err, epoch
		c.mu.Unlock()
		e.ObserveResidentChanged(context.Background(), id)
	}()
}

// closeResidentControl stops a running drain and waits for it, leaving the
// durable Stopping state to restart recovery.
func (e *Engine) closeResidentControl() {
	c := &e.residentControl
	c.mu.Lock()
	c.closed = true
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()
	c.wg.Wait()
}
