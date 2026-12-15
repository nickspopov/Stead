package slack

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ModelHandler switches the model of an existing conversation from its next run.
type ModelHandler interface {
	ConversationModel(context.Context, string) (provider, model, thinking string, err error)
	SetConversationModel(ctx context.Context, id, provider, model, thinking string) error
}

// Validation may wait on the provider auth lock; it must not stall /stead stop.
var modelSwitchTimeout = 10 * time.Second

const modelUsage = "Usage: /stead model shows this route's model; /stead model provider/model [thinking] switches it from the next run."

func (s *Service) modelControl(ctx context.Context, e inbound, args []string) (string, error) {
	h, ok := s.handler.(ModelHandler)
	if !ok {
		return "Model switching is unavailable in this runtime.", nil
	}
	if len(args) > 2 {
		return modelUsage, nil
	}
	r, err := s.ledger.byAlias(ctx, aliasKey(e))
	if errors.Is(err, sql.ErrNoRows) {
		return "No bound session here. /stead model works in a DM with this agent. " + modelUsage, nil
	}
	if err != nil {
		return "", err
	}
	if r.ResidentEpoch > 0 {
		return "This thread is routed to the Resident; its model belongs to the Resident settings.", nil
	}
	if len(args) > 0 {
		thinking := ""
		if len(args) == 2 {
			thinking = args[1]
		}
		switchCtx, cancel := context.WithTimeout(ctx, modelSwitchTimeout)
		err = h.SetConversationModel(switchCtx, r.Conversation, "", args[0], thinking)
		timedOut := errors.Is(switchCtx.Err(), context.DeadlineExceeded)
		cancel()
		if timedOut {
			return fmt.Sprintf("Model not changed: validation did not finish within %s. Retry, or use stead model set MODEL --conversation ID.", modelSwitchTimeout), nil
		}
		if err != nil {
			return "Model not changed: " + err.Error(), nil
		}
	}
	provider, model, thinking, err := h.ConversationModel(ctx, r.Conversation)
	if err != nil {
		return "Model unavailable: " + err.Error(), nil
	}
	if thinking == "" {
		thinking = "default"
	}
	text := fmt.Sprintf("Route %s model: %s/%s, thinking %s.", r.ID, provider, model, thinking)
	if len(args) > 0 {
		text = fmt.Sprintf("Route %s switched to %s/%s, thinking %s. Applies from the next run; a running turn keeps its model. History is kept.", r.ID, provider, model, thinking)
	}
	return text, nil
}
