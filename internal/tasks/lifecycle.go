package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s *Service) Rename(ctx context.Context, caller, child, name string) (Agent, error) {
	if name == "" || len(name) > 128 {
		return Agent{}, errors.New("tasks: name must be 1..128 bytes")
	}
	if child == "" {
		child = caller
	}
	var parent, status string
	if err := s.db.QueryRowContext(ctx, `SELECT parent_id,status FROM agents WHERE id=?`, child).Scan(&parent, &status); err != nil {
		return Agent{}, err
	}
	if caller != child && parent != caller {
		return Agent{}, errors.New("tasks: rename requires self or direct child")
	}
	if status == "deleted" {
		return Agent{}, ErrRecipientCancelled
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agents SET name=? WHERE id=? AND status<>'deleted'`, name, child); err != nil {
		return Agent{}, err
	}
	return s.Observe(ctx, caller, child)
}

// recipientOwned is sent work its recipient still needs after the sender is
// deleted: work not finished, a turn whose parent notice is not admitted or
// whose delivery is not acknowledged yet, and the turn a waiting recipient's
// wake takes its origin from. withdrawUnread removes the unread messages.
const recipientOwned = `(status IN ('pending','running','cancelling','receipt_unknown','awaiting_response')
 OR (notify_parent<>0 AND notified=0 AND status<>'cancelled')
 OR delivery_status IN ('pending','delivering')
 OR EXISTS (SELECT 1 FROM agents a WHERE a.id=work.conversation_id AND a.deferred_work=work.id))`

// withdrawUnread removes the queued messages of a deleted sender that scope
// selects (one placeholder, for arg). A message claimed at the deletion can
// return to the queue unread, so requeueing calls it too. A completion notice
// stays: it is the parent's wake. So does a message with an engine receipt: a
// run took it and the steering commit failed; reconcileSteering settles it.
func (s *Service) withdrawUnread(ctx context.Context, tx *sql.Tx, scope, arg string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM work WHERE `+scope+` AND status='pending' AND dedup_key NOT LIKE 'completion:%' AND EXISTS (SELECT 1 FROM agents a WHERE a.id=work.sender_id AND a.status='deleted')`, arg)
	if err != nil {
		return err
	}
	var queued []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		queued = append(queued, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	engine, receipts := s.cfg.Engine.(InputReceipts)
	withdrawn := false
	for _, id := range queued {
		if receipts {
			if status, _, err := engine.InputReceipt(ctx, "task:"+id); err != nil {
				return err
			} else if status != "unknown" {
				continue
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM work WHERE id=?`, id); err != nil {
			return err
		}
		withdrawn = true
	}
	if !withdrawn {
		return nil
	}
	return settleIdle(ctx, tx)
}

// settleIdle returns agents left pending without any work to the outcome of
// their last finished turn.
func settleIdle(ctx context.Context, tx *sql.Tx) error {
	const last = ` FROM work t WHERE t.conversation_id=a.id AND t.status IN ('completed','failed','interrupted')`
	_, err := tx.ExecContext(ctx, `UPDATE agents AS a SET (status,error)=(SELECT t.status,t.error`+last+` ORDER BY t.finished_ns DESC,t.created_ns DESC LIMIT 1) WHERE a.status='pending' AND NOT `+ownActiveWork+` AND EXISTS (SELECT 1`+last+`)`)
	return err
}

// Delete leaves only identity/ownership tombstones before host history cleanup.
// It can be retried after a partial host cleanup failure; no input is replayed.
func (s *Service) Delete(ctx context.Context, parent, child string) error {
	// Delete is rare and may overlap a descendant delete; serialize only this
	// lifecycle operation, never model execution or ordinary task admission.
	s.deleteMu.Lock()
	defer s.deleteMu.Unlock()
	var owner string
	if err := s.db.QueryRowContext(ctx, `SELECT parent_id FROM agents WHERE id=?`, child).Scan(&owner); err != nil {
		return err
	}
	if owner != parent {
		return errors.New("tasks: delete requires a direct child")
	}
	if s.cfg.DeleteConversation == nil {
		return errors.New("tasks: child history cleanup unavailable")
	}
	if err := s.Cancel(ctx, parent, child); err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE descendants(id) AS (SELECT id FROM agents WHERE id=? UNION ALL SELECT a.id FROM agents a JOIN descendants d ON a.parent_id=d.id) SELECT id FROM descendants`, child)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='deleted',result='',error='',model='',thinking='',progress='',parent_destination='' WHERE id=?`, id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM work WHERE conversation_id=?`, id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM jobs WHERE conversation_id=?`, id); err != nil {
			return err
		}
	}
	// Before the finished messages go: they can hold a recipient's last outcome.
	for _, id := range ids {
		if err = s.withdrawUnread(ctx, tx, "sender_id=?", id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if _, err = tx.ExecContext(ctx, `DELETE FROM work WHERE sender_id=? AND NOT `+recipientOwned, id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	var cleanupErr error
	for _, id := range ids {
		cleanupErr = errors.Join(cleanupErr, s.cfg.DeleteConversation(ctx, id))
	}
	return cleanupErr
}

func (s *Service) CollectTargets(ctx context.Context, parent string, targets []string, timeout time.Duration) ([]Agent, error) {
	if timeout < 0 || timeout > 30*time.Second {
		return nil, errors.New("tasks: collect timeout must be 0..30000ms")
	}
	if timeout > 0 && s.IsWorkerConversation(parent) {
		return nil, errors.New("tasks: blocking collect inside a task worker can starve children; finish the turn and use completion wakeup")
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		agents, err := s.Collect(ctx, parent)
		if err != nil {
			return nil, err
		}
		selected := agents
		if len(targets) > 0 {
			selected = []Agent{}
			seen := map[string]bool{}
			for _, target := range targets {
				found := false
				for _, a := range agents {
					if a.ID == target || a.Name == target {
						found = true
						if !seen[a.ID] {
							selected = append(selected, a)
							seen[a.ID] = true
						}
						break
					}
				}
				if !found {
					return nil, errors.New("tasks: collect target is not a direct child")
				}
			}
		}
		settled := true
		for _, a := range selected {
			if a.Status == "pending" || a.Status == "running" || a.Status == "waiting" {
				settled = false
			}
		}
		if settled || timeout == 0 {
			return selected, nil
		}
		timer := time.NewTimer(s.cfg.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-deadline.C:
			timer.Stop()
			return selected, nil
		case <-timer.C:
		}
	}
}

func (s *Service) RequireActive(ctx context.Context, id string) error {
	var denied int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE id=? AND status='deleted'`, id).Scan(&denied); err != nil {
		return err
	}
	if denied != 0 {
		return ErrRecipientCancelled
	}
	return nil
}

func (s *Service) IsWorkerConversation(conversation string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, run := range s.active {
		if run.conv == conversation {
			return true
		}
	}
	return false
}
