package host

import (
	"context"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/engine"
)

// Owner actions on the goal a conversation has. Setting one is input
// (InputRequest.Goal).
const (
	CommandGoalEdit   = "goal.edit"
	CommandGoalPause  = "goal.pause"
	CommandGoalResume = "goal.resume"
	CommandGoalClear  = "goal.clear"
	CommandGoalClose  = "goal.close"
)

// GoalRequest acts on the goal GoalID, so an owner never changes a goal he has
// not seen. Text and Revision, the text it was made from, belong to goal.edit.
type GoalRequest struct {
	RequestID, Type, ConversationID, GoalID, Text, Revision string
}

// GoalCommand is the owner's action on a goal. Except for goal.edit, repeating
// one that has its effect already is accepted and changes nothing. The receipt
// commits with the effect.
func (h *Host) GoalCommand(ctx context.Context, req GoalRequest) (Receipt, error) {
	sum := digest(req.Type, req.ConversationID, req.GoalID, req.Text, req.Revision)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, req.Type, sum)
	if err != nil {
		return Receipt{}, err
	}
	durable := context.WithoutCancel(ctx)
	if r != nil {
		// The message of a resume may not have been sent when its receipt was stored.
		if req.Type == CommandGoalResume {
			if err = h.Engine.FinishGoalResume(durable, req.ConversationID); err != nil {
				return Receipt{}, fmt.Errorf("%w: %v", ErrUnknown, err)
			}
		}
		r.Duplicate = true
		return *r, nil
	}
	if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: req.Type, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	states, err := storedReceipt(receipt)
	if err != nil {
		return Receipt{}, err
	}
	switch req.Type {
	case CommandGoalEdit:
		err = h.Engine.EditOwnerGoal(durable, req.ConversationID, req.GoalID, req.Revision, req.Text, states)
	case CommandGoalPause:
		err = h.Engine.PauseOwnerGoal(durable, req.ConversationID, req.GoalID, states)
	case CommandGoalResume:
		err = h.Engine.ResumeOwnerGoal(durable, req.ConversationID, req.GoalID, states)
	case CommandGoalClear:
		err = h.Engine.ClearOwnerGoal(durable, req.ConversationID, req.GoalID, states)
	case CommandGoalClose:
		err = h.Engine.CloseOwnerGoal(durable, req.ConversationID, req.GoalID, states)
	default:
		return Receipt{}, fmt.Errorf("%w: unknown goal command %q", ErrInvalid, req.Type)
	}
	h.emit(req.ConversationID, "conversations", "snapshot")
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// Goal returns the goal of a conversation for clients (engine.GoalView).
func (h *Host) Goal(ctx context.Context, conversation string) (*engine.GoalView, error) {
	if h.Engine.Harness == nil {
		return nil, nil
	}
	return h.Engine.GoalView(ctx, conversation)
}
