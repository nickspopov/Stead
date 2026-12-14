package tasks

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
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

// NowAgent is an agent of the profile-wide Now view.
type NowAgent struct {
	Agent
	RootID string // the root conversation that owns the agent's tree
	Depth  int    // 1 = direct child of the root
	// Active: the agent is pending, running or waiting, or its own work has
	// not finished.
	Active bool
	// FinishedAt is the newest completion of the agent's own work, zero when
	// none finished.
	FinishedAt time.Time
}

// NowAgents lists every active agent and every agent in keep, then the
// settled agents whose work finished at or after since, newest first; each
// comes with its ancestors. Settled agents beyond limit (ancestors they bring
// included) are left out and reported as truncated; active and kept ones
// never are. Trees with active agents come first, then the most recently
// spawned; within a tree parents come before children and siblings by name.
func (s *Service) NowAgents(ctx context.Context, since time.Time, limit int, keep []string) ([]NowAgent, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	type row struct {
		order    int64
		parent   string
		active   bool
		finished int64
	}
	all := map[string]row{}
	rows, err := tx.QueryContext(ctx, `SELECT a.rowid,a.id,a.parent_id,a.status IN ('pending','running') OR a.deferred_work<>'' OR `+ownActiveWork+`,
 COALESCE((SELECT MAX(finished_ns) FROM work WHERE conversation_id=a.id),0) FROM agents a WHERE a.status<>'deleted'`)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var id string
		var r row
		if err = rows.Scan(&r.order, &id, &r.parent, &r.active, &r.finished); err != nil {
			rows.Close()
			return nil, false, err
		}
		all[id] = r
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	chosen := map[string]bool{}
	// route lists id and its ancestors not chosen yet.
	route := func(id string) []string {
		var ids []string
		for {
			if _, ok := all[id]; !ok || chosen[id] {
				return ids
			}
			ids = append(ids, id)
			id = all[id].parent
		}
	}
	var recent []string
	for id, r := range all {
		if r.active {
			for _, id := range route(id) {
				chosen[id] = true
			}
		} else if r.finished >= since.UnixNano() {
			recent = append(recent, id)
		}
	}
	for _, id := range keep {
		for _, id := range route(id) {
			chosen[id] = true
		}
	}
	sort.Slice(recent, func(i, j int) bool {
		a, b := all[recent[i]], all[recent[j]]
		return a.finished > b.finished || a.finished == b.finished && a.order > b.order
	})
	truncated, past := false, 0
	for _, id := range recent {
		ids := route(id)
		if past+len(ids) > limit {
			truncated = true
			break
		}
		past += len(ids)
		for _, id := range ids {
			chosen[id] = true
		}
	}
	if len(chosen) == 0 {
		return []NowAgent{}, truncated, tx.Commit()
	}
	ids := make([]any, 0, len(chosen))
	for id := range chosen {
		ids = append(ids, id)
	}
	rows, err = tx.QueryContext(ctx, `SELECT id,parent_id,name,`+agentStatus+`,result,error,model,thinking,memory,progress FROM agents WHERE id IN (?`+strings.Repeat(",?", len(ids)-1)+`) ORDER BY name`, ids...)
	if err != nil {
		return nil, false, err
	}
	children := map[string][]Agent{}
	for rows.Next() {
		var a Agent
		if err = rows.Scan(&a.ID, &a.ParentID, &a.Name, &a.Status, &a.Result, &a.Error, &a.Model, &a.Thinking, &a.Memory, &a.Progress); err != nil {
			rows.Close()
			return nil, false, err
		}
		children[a.ParentID] = append(children[a.ParentID], a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	type tree struct {
		root   string
		active bool
		order  int64
	}
	var trees []tree
	for parent, agents := range children {
		if _, ok := all[parent]; ok {
			continue
		}
		t := tree{root: parent}
		for queue := append([]Agent(nil), agents...); len(queue) > 0; queue = queue[1:] {
			r := all[queue[0].ID]
			t.active = t.active || r.active
			t.order = max(t.order, r.order)
			queue = append(queue, children[queue[0].ID]...)
		}
		trees = append(trees, t)
	}
	sort.Slice(trees, func(i, j int) bool {
		if trees[i].active != trees[j].active {
			return trees[i].active
		}
		return trees[i].order > trees[j].order
	})
	out := make([]NowAgent, 0, len(chosen))
	for _, t := range trees {
		type level struct {
			id    string
			depth int
		}
		for queue := []level{{t.root, 0}}; len(queue) > 0; queue = queue[1:] {
			for _, a := range children[queue[0].id] {
				r := all[a.ID]
				agent := NowAgent{Agent: a, RootID: t.root, Depth: queue[0].depth + 1, Active: r.active}
				if r.finished > 0 {
					agent.FinishedAt = time.Unix(0, r.finished).UTC()
				}
				out = append(out, agent)
				queue = append(queue, level{a.ID, agent.Depth})
			}
		}
	}
	return out, truncated, tx.Commit()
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
