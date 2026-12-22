package host

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

const CommandPin = "conversation.pin"

type PinRequest struct {
	RequestID, ConversationID string
	Pinned                    bool
}

// PinConversation pins or unpins one root conversation for every client. It
// names one conversation and the wanted state, so clients that change different
// pins at once keep each other's.
func (h *Host) PinConversation(ctx context.Context, req PinRequest) (Receipt, error) {
	sum := digest(CommandPin, req.ConversationID, fmt.Sprint(req.Pinned))
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandPin, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	if ok, err := h.pinnable(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	} else if !ok {
		return Receipt{}, fmt.Errorf("%w: only root conversations other than the Resident can be pinned", ErrUnsupported)
	}
	durable := context.WithoutCancel(ctx)
	changed, err := h.Store.SetConversationPinned(durable, req.ConversationID, req.Pinned)
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandPin, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	if err = h.writeReceipt(durable, receipt); err != nil {
		return Receipt{}, err
	}
	if changed {
		h.emit(req.ConversationID, "conversations")
	}
	return receipt, nil
}

// ImportPins takes over pins a client kept before pins were shared
// (store.ImportPins). A stored list may name conversations that are gone or
// cannot be pinned; those are left out.
func (h *Host) ImportPins(ctx context.Context, conversations []string) error {
	ids := []string{}
	for _, id := range conversations {
		ok, err := h.pinnable(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if ok {
			ids = append(ids, id)
		}
	}
	changed, err := h.Store.ImportPins(context.WithoutCancel(ctx), ids)
	if err == nil && changed {
		h.emit("", "conversations")
	}
	return err
}

func (h *Host) pinnable(ctx context.Context, id string) (bool, error) {
	origin, err := h.Origin(ctx, id)
	if err != nil || origin == OriginChild || store.IsArchive(id) {
		return false, err
	}
	resident, err := h.Store.IsResident(ctx, id)
	return !resident, err
}
