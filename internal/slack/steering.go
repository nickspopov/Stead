package slack

import (
	"context"
	"encoding/json"
	"github.com/nickspopov/stead/internal/input"
)

// SteeringInput is one durable receipt admitted to the current engine run.
type SteeringInput = input.SteeringInput

// SteeringHandler consumes input only at engine safe points. A final empty poll
// closes intake; messages received after that boundary belong to the next run.
type SteeringHandler interface {
	RespondSteered(context.Context, string, string, string, []Attachment, func(context.Context, bool) ([]SteeringInput, error)) (string, error)
}

func (s *Service) steering(root queued, r route) func(context.Context, bool) ([]SteeringInput, error) {
	closed := false
	return func(ctx context.Context, final bool) ([]SteeringInput, error) {
		if closed {
			return nil, nil
		}
		pending, err := s.ledger.claimSteering(ctx, root, r)
		if err != nil {
			return nil, err
		}
		if final && len(pending) == 0 {
			closed = true
		}
		inputs := make([]SteeringInput, 0, len(pending))
		for _, q := range pending {
			inputs = append(inputs, SteeringInput{InputKey: s.ledger.inputID(q.Seq), Text: s.inputContext(ctx, q.Event, r.Conversation) + q.Event.Text, Attachments: s.attachments(ctx, q.Event.Files), Peer: s.peer(q.Event)})
		}
		return inputs, nil
	}
}

// claimSteering atomically selects a bounded snapshot of pending plain inputs.
// File amendments keep their successful-source dependency and run separately.
func (l *ledger) claimSteering(ctx context.Context, root queued, r route) ([]queued, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM inbox WHERE seq=? AND state='running'`, root.Seq).Scan(&active); err != nil {
		return nil, err
	}
	if active == 0 {
		return nil, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, `SELECT i.seq,i.body,i.kind FROM inbox i
 WHERE i.seq>? AND i.channel=? AND i.state='pending' AND i.kind IN ('message','mention') AND i.source_seq=0 AND i.resident_epoch=0
 AND coalesce((SELECT a.route_id FROM aliases a WHERE a.key=? || i.thread),
 CASE WHEN json_extract(i.body,'$.direct')=1 THEN (SELECT a.route_id FROM aliases a WHERE a.key=?) END)=?
 AND NOT EXISTS (SELECT 1 FROM inbox c WHERE c.seq>? AND c.seq<i.seq AND c.channel=i.channel AND c.kind='command'
 AND (trim(json_extract(c.body,'$.text'))=? OR (trim(json_extract(c.body,'$.text'))='new dm' AND json_extract(c.body,'$.direct')=1)))
 ORDER BY i.seq LIMIT 16`, root.Seq, r.Channel, root.Event.Workspace+"/"+r.Channel+"/", root.Event.Workspace+"/"+r.Channel+"/", r.ID, root.Seq, "new "+r.ID)
	if err != nil {
		return nil, err
	}
	var candidates []queued
	for rows.Next() {
		var q queued
		var kind string
		if err = rows.Scan(&q.Seq, &q.Body, &kind); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal([]byte(q.Body), &q.Event); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, q)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var admitted []queued
	for _, q := range candidates {

		res, err := tx.ExecContext(ctx, `UPDATE inbox SET state='running',route_id=?,steer_root=? WHERE seq=? AND state='pending' AND source_seq=0`, r.ID, root.Seq, q.Seq)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			continue
		}
		alias := q.Event
		if alias.Thread == "" {
			alias.Thread = alias.TS
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO aliases(key,route_id) VALUES(?,?)`, aliasKey(alias), r.ID); err != nil {
			return nil, err
		}
		admitted = append(admitted, q)
		if len(admitted) == 16 {
			break
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return admitted, nil
}
