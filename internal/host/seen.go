package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/nickspopov/stead/internal/store"
)

// Attention is what waits to be seen in a conversation; a zero part means
// nothing of that kind. Reminders are not part of it: they wait for an answer.
type Attention struct {
	store.Unseen
	// FailedJob is the position of the newest failed job occurrence, 0 when seen.
	FailedJob int64
}

// Attention returns what the owner has not seen, by conversation; an empty id
// means every conversation. One in Background is absent.
func (h *Host) Attention(ctx context.Context, conversation string) (map[string]Attention, error) {
	unseen, err := h.Store.Unseen(ctx, conversation)
	if err != nil {
		return nil, err
	}
	failed, err := h.failedJobs(ctx, conversation)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Attention, len(unseen))
	for id, u := range unseen {
		a := Attention{Unseen: u}
		if failed[id] > u.SeenFailedJob {
			a.FailedJob = failed[id]
		}
		out[id] = a
	}
	return out, nil
}

func (h *Host) failedJobs(ctx context.Context, conversation string) (map[string]int64, error) {
	if h.Tasks == nil {
		return nil, nil
	}
	return h.Tasks.FailedJobs(ctx, conversation)
}

// MarkSeen records what a client showed the owner of a root conversation and,
// when that is news, tells every client to read the list again. It needs no
// receipt: a repeated report changes nothing.
func (h *Host) MarkSeen(ctx context.Context, conversation string, seen store.Seen) error {
	// Not requireRoot: this admits nothing, so it also works while the Resident is Off.
	origin, err := h.Origin(ctx, conversation)
	if err != nil {
		return err
	}
	if origin == OriginChild || store.IsArchive(conversation) {
		return fmt.Errorf("%w: only root conversations keep what was seen", ErrReadOnly)
	}
	// Like the other parts, a position that does not exist says nothing.
	failed, err := h.failedJobs(ctx, conversation)
	if err != nil {
		return err
	}
	if seen.FailedJob > failed[conversation] {
		seen.FailedJob = 0
	}
	changed, err := h.Store.MarkSeen(context.WithoutCancel(ctx), conversation, seen)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: conversation", ErrNotFound)
	}
	if err == nil && changed {
		h.emit(conversation, "conversations")
	}
	return err
}
