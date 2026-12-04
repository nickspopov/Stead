package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// CanObserve limits history and status observation to the nuclear family.
func (s *Service) CanObserve(ctx context.Context, viewer, target string) error {
	if err := s.RequireActive(ctx, viewer); err != nil {
		return err
	}
	if err := s.RequireActive(ctx, target); err != nil {
		return err
	}
	if viewer == "" || target == "" {
		return errors.New("tasks: viewer and target required")
	}
	if viewer == target {
		return nil
	}
	var related int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agents WHERE
 (id=? AND parent_id=?) OR (id=? AND parent_id=?) OR
 (id=? AND parent_id<>'' AND parent_id=(SELECT parent_id FROM agents WHERE id=?) AND id<>?)`,
		viewer, target, target, viewer, viewer, target, target).Scan(&related)
	if err != nil {
		return err
	}
	if related == 0 {
		allowed, err := s.rootPeers(ctx, viewer, target)
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("tasks: observation requires a parent, child, sibling or authorized same-home root relationship")
		}
	}
	return nil
}

func (s *Service) Observe(ctx context.Context, viewer, target string) (Agent, error) {
	if err := s.CanObserve(ctx, viewer, target); err != nil {
		return Agent{}, err
	}
	var a Agent
	err := s.db.QueryRowContext(ctx, `SELECT id,parent_id,name,`+agentStatus+`,result,error,model,thinking,progress FROM agents WHERE id=?`, target).Scan(&a.ID, &a.ParentID, &a.Name, &a.Status, &a.Result, &a.Error, &a.Model, &a.Thinking, &a.Progress)
	if errors.Is(err, sql.ErrNoRows) {
		// Root conversations live in the engine, not the subagent table.
		return Agent{ID: target, Status: "conversation"}, nil
	}
	return a, err
}

func (s *Service) Family(ctx context.Context, viewer string) ([]Agent, error) {
	children, err := s.Collect(ctx, viewer)
	if err != nil {
		return nil, err
	}
	var parent string
	err = s.db.QueryRowContext(ctx, `SELECT parent_id FROM agents WHERE id=?`, viewer).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		if s.cfg.ListRootPeers != nil {
			peers, err := s.cfg.ListRootPeers(ctx, viewer)
			if err != nil {
				return nil, err
			}
			seen := map[string]bool{viewer: true}
			for _, peer := range peers {
				if seen[peer] {
					continue
				}
				seen[peer] = true
				allowed, err := s.rootPeers(ctx, viewer, peer)
				if err != nil {
					return nil, err
				}
				if allowed {
					children = append(children, Agent{ID: peer, Status: "conversation"})
				}
			}
		}
		return children, nil
	}
	if err != nil {
		return nil, err
	}
	if parent != "" {
		a, err := s.Observe(ctx, viewer, parent)
		if err != nil {
			return nil, err
		}
		children = append(children, a)
		siblings, err := s.Collect(ctx, parent)
		if err != nil {
			return nil, err
		}
		for _, a := range siblings {
			if a.ID != viewer {
				children = append(children, a)
			}
		}
	}
	return children, nil
}

const progressNotifyInterval = 10 * time.Second

func (s *Service) Progress(ctx context.Context, childID, text string) error {
	if len(text) == 0 || len(text) > 512 {
		return errors.New("tasks: progress must be 1..512 bytes")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var parent string
	var lastNotified int64
	err = tx.QueryRowContext(ctx, `SELECT parent_id,progress_notified_ns FROM agents WHERE id=? AND status NOT IN ('cancelled','deleted')`, childID).Scan(&parent, &lastNotified)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("tasks: progress requires a non-cancelled subagent")
	}
	if err != nil {
		return err
	}
	now := time.Now().UnixNano()
	notify := s.cfg.NotifyProgress != nil && now-lastNotified >= int64(progressNotifyInterval)
	if notify {
		lastNotified = now
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET progress=?,progress_notified_ns=? WHERE id=?`, text, lastNotified, childID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if notify {
		// Progress is already durable even if its optional UI notification fails.
		if err = s.cfg.NotifyProgress(ctx, parent, childID, text); err != nil {
			s.report(err)
			return err
		}
	}
	return nil
}

// AgentRoots lists root conversations that own subagents, most recently
// spawned first.
func (s *Service) AgentRoots(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT parent_id FROM agents WHERE parent_id NOT IN (SELECT id FROM agents) GROUP BY parent_id ORDER BY MAX(rowid) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := []string{}
	for rows.Next() {
		var root string
		if err = rows.Scan(&root); err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
}

// Parent identifies task-owned subagents without treating root conversation IDs
// as agent records. Session management uses this for root/child authorization.
func (s *Service) Parent(ctx context.Context, id string) (parent string, isChild bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT parent_id FROM agents WHERE id=?`, id).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return parent, err == nil, err
}
