package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// unsettledDescendants lists each direct child of conversation whose subtree
// has active work, finished work whose parent notice is not yet admitted, or
// a waiting agent. Such work will wake the conversation later through the
// parent-notification path.
const unsettledDescendants = `WITH RECURSIVE descendants(child,id) AS (SELECT id,id FROM agents WHERE parent_id=? AND status NOT IN ('cancelled','deleted') UNION ALL SELECT d.child,a.id FROM agents a JOIN descendants d ON a.parent_id=d.id WHERE a.status NOT IN ('cancelled','deleted'))
 SELECT DISTINCT d.child FROM descendants d WHERE EXISTS (SELECT 1 FROM work w WHERE w.conversation_id=d.id AND (w.status IN ('pending','running','cancelling','receipt_unknown','awaiting_response') OR (w.notify_parent<>0 AND w.notified=0 AND w.status IN ('completed','failed','interrupted'))))
 OR EXISTS (SELECT 1 FROM agents a WHERE a.id=d.id AND a.deferred_work<>'')`

// unsettledChildren: any direct child of conversation is in unsettledDescendants.
const unsettledChildren = `SELECT EXISTS (` + unsettledDescendants + `)`

// HasUnsettledChildren reports unsettledChildren of conversation.
func (s *Service) HasUnsettledChildren(ctx context.Context, conversation string) (bool, error) {
	var unsettled bool
	err := s.db.QueryRowContext(ctx, unsettledChildren, conversation).Scan(&unsettled)
	return unsettled, err
}

// UnsettledChildren lists the direct children in unsettledDescendants of conversation.
func (s *Service) UnsettledChildren(ctx context.Context, conversation string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, unsettledDescendants, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []string
	for rows.Next() {
		var child string
		if err = rows.Scan(&child); err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	return children, rows.Err()
}

// HasPendingInput reports admitted input for conversation that has not been answered yet.
func (s *Service) HasPendingInput(ctx context.Context, conversation string) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM work WHERE conversation_id=? AND status IN ('pending','awaiting_response'))`, conversation).Scan(&pending)
	return pending, err
}

// Subtree lists conversation and every descendant agent, whatever its status.
func (s *Service) Subtree(ctx context.Context, conversation string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE tree(id) AS (SELECT ? UNION SELECT a.id FROM agents a JOIN tree t ON a.parent_id=t.id) SELECT id FROM tree`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SubtreeUnsettled reports admitted work of conversation or of any descendant
// that has not finished (pending, claimed, steered or cancelling), finished
// descendant work whose parent notice is not admitted yet, or a waiting agent
// in the subtree. One query, so the work rows and the notice outbox are read
// consistently.
func (s *Service) SubtreeUnsettled(ctx context.Context, conversation string) (bool, error) {
	var unsettled bool
	err := s.db.QueryRowContext(ctx, `WITH RECURSIVE tree(id) AS (SELECT ? UNION SELECT a.id FROM agents a JOIN tree t ON a.parent_id=t.id)
 SELECT EXISTS (SELECT 1 FROM work w JOIN tree t ON w.conversation_id=t.id WHERE w.status IN ('pending','running','cancelling','receipt_unknown','awaiting_response'))
 OR EXISTS (SELECT 1 FROM work w JOIN agents a ON a.id=w.conversation_id JOIN tree t ON t.id=a.id WHERE a.status<>'cancelled' AND w.notify_parent<>0 AND w.notified=0 AND w.status IN ('completed','failed','interrupted'))
 OR EXISTS (SELECT 1 FROM agents a JOIN tree t ON t.id=a.id WHERE a.deferred_work<>'')`, conversation).Scan(&unsettled)
	return unsettled, err
}

// LastWorkError is the status and error of conversation's most recently finished
// work; both are empty when it has none.
func (s *Service) LastWorkError(ctx context.Context, conversation string) (status, errText string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT status,error FROM work WHERE conversation_id=? AND finished_ns>0 ORDER BY finished_ns DESC LIMIT 1`, conversation).Scan(&status, &errText)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return status, errText, err
}

// Version changes whenever the database commits a change. The service uses
// one connection, so total_changes() counts its own writes and data_version
// counts commits by other connections or processes. Equal versions around a
// series of reads mean no commit happened in between.
func (s *Service) Version(ctx context.Context) (string, error) {
	var changes, version int64
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&changes); err != nil {
		return "", err
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d", changes, version), nil
}

// StopSubtree is the task side of an owner stop of conversation's subtree, in
// one transaction: every descendant at any depth that is still working
// (pending or running, or with unfinished work), including one under a
// finished parent, becomes cancelled with its work and jobs; every
// undelivered parent notice in the subtree is dropped. Finished agents keep
// their status, result and jobs. members lists every descendant, cancelled
// the ones stopped here; the caller cancels their runs and shells.
func (s *Service) StopSubtree(ctx context.Context, conversation string) (members, cancelled []string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE tree(id) AS (SELECT id FROM agents WHERE parent_id=? UNION SELECT a.id FROM agents a JOIN tree t ON a.parent_id=t.id)
 SELECT a.id, a.status IN ('pending','running') OR a.deferred_work<>'' OR EXISTS (SELECT 1 FROM work w WHERE w.conversation_id=a.id AND w.status IN ('pending','running','receipt_unknown','awaiting_response'))
 FROM agents a JOIN tree t ON a.id=t.id`, conversation)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id string
		var active bool
		if err = rows.Scan(&id, &active); err != nil {
			rows.Close()
			return nil, nil, err
		}
		members = append(members, id)
		if active {
			cancelled = append(cancelled, id)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	for _, id := range cancelled {
		if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='cancelled',error='stopped by owner',deferred_work='' WHERE id=? AND status<>'deleted'`, id); err != nil {
			return nil, nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work SET status=CASE WHEN status='running' THEN 'cancelling' ELSE 'cancelled' END,error='stopped by owner',finished_ns=CASE WHEN status='running' THEN finished_ns ELSE ? END WHERE conversation_id=? AND status IN ('pending','running','receipt_unknown','awaiting_response')`, time.Now().UnixNano(), id); err != nil {
			return nil, nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET enabled=0,cancelled=1 WHERE conversation_id=?`, id); err != nil {
			return nil, nil, err
		}
	}
	for _, id := range members {
		if _, err = tx.ExecContext(ctx, `UPDATE work SET notified=1 WHERE conversation_id=? AND notify_parent<>0 AND notified=0`, id); err != nil {
			return nil, nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, err
	}
	for _, id := range cancelled {
		s.cancelActive(id)
	}
	return members, cancelled, nil
}

// OpenInputs lists the admitted work of conversation that is not finished,
// oldest first, without the probes of watches, which wake nobody. Work of an active run stays listed until its worker settles
// it, so a caller that asks what is still to come checks the input receipts.
func (s *Service) OpenInputs(ctx context.Context, conversation string) ([]OpenInput, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,status,source FROM work WHERE conversation_id=? AND kind<>'watch' AND status IN ('pending','running','receipt_unknown','awaiting_response') ORDER BY created_ns,id`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []OpenInput
	for rows.Next() {
		var input OpenInput
		var raw string
		if err = rows.Scan(&input.ID, &input.Status, &raw); err != nil {
			return nil, err
		}
		if input.Source, err = rowSource(input.ID, raw); err != nil {
			return nil, err
		}
		open = append(open, input)
	}
	return open, rows.Err()
}

// OpenInput is one row of OpenInputs; its input key is "task:" + ID.
type OpenInput struct {
	ID, Status string
	Source     store.Source
}

// HasEnabledJob reports a schedule, heartbeat or watch that will wake conversation.
func (s *Service) HasEnabledJob(ctx context.Context, conversation string) (bool, error) {
	var enabled bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE conversation_id=? AND enabled=1 AND cancelled=0)`, conversation).Scan(&enabled)
	return enabled, err
}
