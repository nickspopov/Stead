package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
	"math"
)

func (e *Engine) ProcessGeneration(ctx context.Context, id string) (int64, error) {
	raw, err := e.Store.GetState(ctx, "process-generation/"+id)
	if err != nil {
		return 0, err
	}
	if len(raw) == 0 {
		return 0, nil
	}
	var generation int64
	if err = json.Unmarshal(raw, &generation); err != nil {
		return 0, err
	}
	if generation < 0 {
		return 0, errors.New("negative process generation")
	}
	return generation, nil
}
func (e *Engine) advanceProcessGeneration(ctx context.Context, id string) error {
	generation, err := e.ProcessGeneration(ctx, id)
	if err != nil {
		return err
	}
	if generation == math.MaxInt64 {
		return fmt.Errorf("process generation exhausted")
	}
	raw, _ := json.Marshal(generation + 1)
	return e.Store.PutState(ctx, "process-generation/"+id, raw)
}

func (e *Engine) NotifyProcess(ctx context.Context, event processes.Event) error {
	e.observe(Event{Kind: EventShellChanged, ConversationID: event.OwnerID, ShellID: event.Handle.ID, Status: event.Handle.Status})
	if event.Handle.Status == "cancelled" {
		return nil
	}
	if err := e.RequireSessionAdmission(ctx, event.OwnerID); err != nil {
		if errors.Is(err, ErrResidentOff) || errors.Is(err, sessions.ErrDeleted) || errors.Is(err, sessions.ErrDeleting) {
			return nil
		}
		return err
	}
	s := e.get(event.OwnerID)
	e.preemptPreparation(s)
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	default:
		return errors.New("process completion deferred until foreground turn ends")
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if e.Processes != nil {
		observed, observeErr := e.Processes.IsObserved(ctx, event.OwnerID, event.Handle.ID)
		if observeErr != nil {
			return observeErr
		}
		if observed {
			return nil
		}
	}
	generation, err := e.ProcessGeneration(ctx, event.OwnerID)
	if err != nil {
		return err
	}
	if generation != event.Handle.Generation {
		return nil
	}
	if e.Tasks == nil {
		return errors.New("task service unavailable")
	}
	data, err := json.Marshal(event.Handle)
	if err != nil {
		return err
	}
	enqueueCtx := ctx
	if event.Destination != nil {
		enqueueCtx = tasks.WithRunDestination(ctx, event.OwnerID, *event.Destination)
	}
	_, err = e.Tasks.Enqueue(enqueueCtx, event.OwnerID, event.ID, "[bash-done]\n"+string(data), store.Source{Kind: "host", Event: "bash-done", ID: event.Handle.ID, OriginRequestID: event.OriginRequestID})
	if errors.Is(err, tasks.ErrRecipientCancelled) || errors.Is(err, tasks.ErrFenced) {
		return nil
	}
	return err
}
