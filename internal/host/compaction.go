package host

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/engine"
)

const CommandCompact = "context.compact"

type CompactRequest struct{ RequestID, ConversationID, Instructions string }

// RequestCompaction records a compaction request for a root. The settled
// receipt means requested; compaction runs at the next model request.
func (h *Host) RequestCompaction(ctx context.Context, req CompactRequest) (Receipt, error) {
	sum := digest(CommandCompact, req.ConversationID, req.Instructions)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandCompact, sum)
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
	if _, err = h.Engine.RequestCompaction(ctx, req.ConversationID, req.Instructions); err != nil {
		if errors.Is(err, engine.ErrUnavailable) {
			return Receipt{}, fmt.Errorf("%w: context unavailable", ErrUnsupported)
		}
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandCompact, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	// The request is idempotent: a lost receipt write is repaired by a same-ID retry.
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "context")
	return receipt, nil
}
