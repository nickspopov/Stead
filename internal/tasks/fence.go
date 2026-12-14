package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// CancelConversation fences work already admitted to this conversation. It does
// not change future schedules or prohibit a later explicit user turn. Engine
// cancellation calls this method, so it deliberately never calls Engine.Cancel.
func (s *Service) CancelConversation(ctx context.Context, conversation string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE work SET finished_ns=CASE WHEN status='running' THEN finished_ns ELSE ? END,status=CASE WHEN status='running' THEN 'cancelling' ELSE 'cancelled' END,error='conversation stopped' WHERE conversation_id=? AND status IN ('pending','running','receipt_unknown','awaiting_response')`, time.Now().UnixNano(), conversation); err != nil {
		return err
	}
	// A stopped waiting child reports to its parent once: an interrupted
	// notice of its own, never a rewrite of a turn that may have notified.
	now := time.Now().UnixNano()
	if _, err = tx.ExecContext(ctx, `INSERT INTO work(id,conversation_id,prompt,status,result,error,scheduled_ns,created_ns,finished_ns,notify_parent) SELECT ?,id,'','interrupted',result,'stopped by owner',?,?,?,2 FROM agents WHERE id=? AND deferred_work<>''`, id(), now, now, now, conversation); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='interrupted',error='stopped by owner',deferred_work='' WHERE id=? AND deferred_work<>''`, conversation); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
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
		if _, err = tx.ExecContext(ctx, `UPDATE work SET finished_ns=?,status='cancelled',error='cancelled by owner' WHERE id=? AND status='pending'`, time.Now().UnixNano(), id); err != nil {
			return nil, err
		}
		outcomes[id] = QueueCancelled
	}
	return outcomes, tx.Commit()
}
