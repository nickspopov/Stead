package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/engine"
)

const CommandCompact = "context.compact"

type CompactRequest struct{ RequestID, ConversationID, Instructions string }

// RequestCompaction records a compaction request for a root and starts it: at
// once when the root is idle, else when its active run ends. The settled
// receipt means requested; completion and failure are in the context status.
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
	go h.compact(req.ConversationID)
	return receipt, nil
}

// ResumeCompactions starts every compaction request still pending from before
// the daemon started.
func (h *Host) ResumeCompactions(ctx context.Context) error {
	keys, err := h.Store.StateKeys(ctx, engine.CompactionPendingPrefix)
	if err != nil {
		return err
	}
	for _, key := range keys {
		conversation := strings.TrimPrefix(key, engine.CompactionPendingPrefix)
		status, err := h.Engine.CompactionStatus(ctx, conversation)
		if err != nil {
			fmt.Fprintf(os.Stderr, "compaction: conversation %s: %v\n", conversation, err)
			continue
		}
		if status.Pending {
			go h.compact(conversation)
		}
	}
	return nil
}

// compact outlives the request; Engine.Close and Stop cancel it through the
// session like a run. Compaction failures are also recorded in the context
// status the clients read.
func (h *Host) compact(conversation string) {
	if err := h.Engine.CompactPending(context.Background(), conversation); err != nil {
		fmt.Fprintf(os.Stderr, "compaction: conversation %s: %v\n", conversation, err)
	}
	h.emit(conversation, "context")
}
