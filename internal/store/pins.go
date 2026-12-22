package store

import (
	"context"
	"encoding/json"
	"fmt"
)

// conversations.pin_order is the owner's pin: NULL when nobody decided yet, 0
// when unpinned, else its place in pin order. Keeping an unpin apart from NULL
// lets ImportPins leave alone what the owner has decided on this host.
const nextPin = "(SELECT COALESCE(MAX(pin_order),0)+1 FROM conversations)"

// SetConversationPinned pins conversation id after the others, or unpins it,
// and reports whether that changed anything. It touches no other pin. states,
// the command receipt, are written in the same transaction: a command that
// changed a pin is never run again.
func (s *Store) SetConversationPinned(ctx context.Context, id string, pinned bool, states map[string]json.RawMessage) (changed bool, err error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("pin conversation: %w", err)
	}
	defer tx.Rollback()
	if err = conversationExists(ctx, tx, id); err != nil {
		return false, err
	}
	statement := "UPDATE conversations SET pin_order=0 WHERE id=? AND pin_order IS NOT 0"
	if pinned {
		statement = "UPDATE conversations SET pin_order=" + nextPin + " WHERE id=? AND COALESCE(pin_order,0)=0"
	}
	if changed, err = changedRow(tx.ExecContext(ctx, statement, id)); err != nil {
		return false, err
	}
	if err = putStatesTx(ctx, tx, states); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("pin conversation: %w", err)
	}
	return changed, nil
}

// ImportPins takes over the pins one client kept for itself, in their order.
// It pins only conversations whose pin nobody has decided on this host, so
// lists of several clients merge, a repeated import changes nothing, and a
// client that comes late does not bring back what was unpinned meanwhile.
func (s *Store) ImportPins(ctx context.Context, ids []string) (changed bool, err error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("import pins: %w", err)
	}
	defer tx.Rollback()
	for _, id := range ids {
		pinned, err := changedRow(tx.ExecContext(ctx, "UPDATE conversations SET pin_order="+nextPin+" WHERE id=? AND pin_order IS NULL", id))
		if err != nil {
			return false, err
		}
		changed = changed || pinned
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("import pins: %w", err)
	}
	return changed, nil
}

func changedRow(result interface{ RowsAffected() (int64, error) }, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("pin conversation: %w", err)
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
