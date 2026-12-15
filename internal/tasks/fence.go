package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// ErrFenced refuses work for a Resident that is not On, or work admitted in an
// earlier epoch of it. Refused work ends cancelled, without delivery or notice.
var ErrFenced = errors.New("tasks: conversation fenced")

const fencedError = "conversation fenced"

// epoch is the current epoch of conversation's work; see Config.ResidentEpoch.
func (s *Service) epoch(ctx context.Context, conversation string, scheduledNS int64) (int64, error) {
	if s.cfg.ResidentEpoch == nil {
		return 0, nil
	}
	return s.cfg.ResidentEpoch(ctx, conversation, scheduledNS)
}

type runEpochKey struct{}

type runEpoch struct {
	conversation string
	epoch        int64
}

// RequireCurrentFence reports ErrFenced when the task run in ctx belongs to
// conversation and was admitted in another epoch than the current one, or the
// conversation is fenced. The engine calls it under the conversation's gate,
// before the run's first write. Runs that are not task work pass.
func (s *Service) RequireCurrentFence(ctx context.Context, conversation string) error {
	run, ok := ctx.Value(runEpochKey{}).(runEpoch)
	if !ok || run.conversation != conversation {
		return nil
	}
	current, err := s.epoch(ctx, conversation, 0)
	if err != nil {
		return err
	}
	if current != run.epoch {
		return fmt.Errorf("work of epoch %d, current %d: %w", run.epoch, current, ErrFenced)
	}
	return nil
}

// FenceConversation cancels the conversation's queued work without delivery or
// parent notice. Claimed work is left to its run. The engine calls it before a
// Resident turns Off and again before it turns On.
func (s *Service) FenceConversation(ctx context.Context, conversation string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE work SET status='cancelled',error=?,finished_ns=? WHERE conversation_id=? AND status='pending'`, fencedError, time.Now().UnixNano(), conversation)
	return err
}

// finishFenced ends claimed work the engine refused with ErrFenced.
func (s *Service) finishFenced(ctx context.Context, w work) {
	_, err := s.db.ExecContext(ctx, `UPDATE work SET status='cancelled',error=?,finished_ns=? WHERE id=? AND status IN ('running','cancelling')`, fencedError, time.Now().UnixNano(), w.id)
	s.report(err)
	if err == nil && w.jobID != "" {
		s.occurred(ctx, w.id)
	}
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
