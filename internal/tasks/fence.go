package tasks

import (
	"context"
	"database/sql"
	"errors"
)

// CancelConversation fences work already admitted to this conversation. It does
// not change future schedules or prohibit a later explicit user turn. Engine
// cancellation calls this method, so it deliberately never calls Engine.Cancel.
func (s *Service) CancelConversation(ctx context.Context, conversation string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE work SET status=CASE WHEN status='running' THEN 'cancelling' ELSE 'cancelled' END,error='conversation stopped' WHERE conversation_id=? AND status IN ('pending','running','receipt_unknown','awaiting_response')`, conversation)
	if err != nil {
		return err
	}
	s.cancelActive(conversation)
	return nil
}

// Outcomes of CancelPending per work id.
const (
	QueueCancelled  = "cancelled"
	QueueNotPending = "not_pending"
	QueueNotFound   = "not_found"
)

// CancelPending cancels only the listed work rows of the conversation that are
// still pending; rows already claimed or finished, and rows not listed, are
// untouched. It returns one outcome per id.
func (s *Service) CancelPending(ctx context.Context, conversation string, ids []string) (map[string]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	outcomes := map[string]string{}
	for _, id := range ids {
		var status string
		err = tx.QueryRowContext(ctx, `SELECT status FROM work WHERE id=? AND conversation_id=?`, id, conversation).Scan(&status)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			outcomes[id] = QueueNotFound
			continue
		case err != nil:
			return nil, err
		case status != "pending":
			outcomes[id] = QueueNotPending
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work SET status='cancelled',error='cancelled by owner' WHERE id=? AND status='pending'`, id); err != nil {
			return nil, err
		}
		outcomes[id] = QueueCancelled
	}
	return outcomes, tx.Commit()
}
