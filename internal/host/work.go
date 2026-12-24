package host

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/tasks"
)

const (
	CommandAgentCancel = "agent.cancel"
	CommandQueueCancel = "queue.cancel"
)

type AgentCancelRequest struct{ RequestID, ConversationID, ChildID string }

// CancelAgent stops one subagent and its descendants (tasks.Service.Cancel).
// The conversation must be an ancestor of the child. Receipt.Scope names the
// child.
func (h *Host) CancelAgent(ctx context.Context, req AgentCancelRequest) (Receipt, error) {
	sum := digest(CommandAgentCancel, req.ConversationID, req.ChildID)
	h.mu.Lock()
	r, err := h.prior(ctx, req.RequestID, CommandAgentCancel, sum)
	h.mu.Unlock()
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	parent, isChild, err := h.Tasks.Parent(ctx, req.ChildID)
	if err != nil {
		return Receipt{}, err
	}
	if !isChild {
		return Receipt{}, fmt.Errorf("%w: subagent", ErrNotFound)
	}
	for ancestor := parent; ancestor != req.ConversationID; {
		next, child, err := h.Tasks.Parent(ctx, ancestor)
		if err != nil {
			return Receipt{}, err
		}
		if !child {
			return Receipt{}, fmt.Errorf("%w: subagent of this conversation", ErrNotFound)
		}
		ancestor = next
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandAgentCancel, ConversationID: req.ConversationID, Status: ReceiptSettled,
		Scope: []string{req.ChildID}, Digest: sum, CreatedAt: time.Now().UTC()}
	if err = h.Tasks.Cancel(ctx, parent, req.ChildID); err != nil {
		receipt.Detail = "cancel partially failed: " + err.Error()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "work")
	return receipt, nil
}

// QueueItems lists admitted, not yet started inputs of a conversation.
func (h *Host) QueueItems(ctx context.Context, conversation string) ([]tasks.QueuedWork, error) {
	return h.Tasks.QueueItems(ctx, conversation)
}

type QueueCancelRequest struct {
	RequestID, ConversationID string
	WorkIDs                   []string
}

// CancelQueued cancels the listed inputs of a root that are still
// pending, with or without an active run. Other work, including inputs
// admitted after the client's preview, is untouched. Receipt.Detail is a JSON
// object of per-id outcomes (tasks.Queue* constants).
func (h *Host) CancelQueued(ctx context.Context, req QueueCancelRequest) (Receipt, error) {
	if len(req.WorkIDs) == 0 {
		return Receipt{}, fmt.Errorf("%w: work_ids is required", ErrInvalid)
	}
	sum := digest(CommandQueueCancel, req.ConversationID, strings.Join(req.WorkIDs, ","))
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandQueueCancel, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	}
	outcomes, err := h.Tasks.CancelPending(ctx, req.ConversationID, req.WorkIDs)
	if err != nil {
		return Receipt{}, err
	}
	detail, err := json.Marshal(outcomes)
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandQueueCancel, ConversationID: req.ConversationID, Status: ReceiptSettled,
		Detail: string(detail), Digest: sum, CreatedAt: time.Now().UTC()}
	// Cancelling is idempotent per id: a lost receipt is repaired by a same-ID retry.
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "snapshot")
	return receipt, nil
}

// ChildStopped is tasks.Config.ChildStopped: the events of the run came before
// its work ended, so a client that read then has a cancelled agent without an end.
func (h *Host) ChildStopped(parent, _ string) {
	h.emit(parent, "work")
}
