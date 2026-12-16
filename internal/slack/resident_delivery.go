package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/emoji"
	"github.com/nickspopov/stead/internal/input"
)

// ResidentFinalPoster reports the durable delivery decision of a Resident run that
// answered inputKey. completed is false while no completed run exists; post is the
// decision recorded by the engine, never derived from the final text here.
type ResidentFinalPoster interface {
	ResidentFinalPost(ctx context.Context, inputKey string) (text string, post, completed bool, err error)
}

// ResidentFailureReporter reports from committed state whether the failed run
// of a Resident Slack input owes it residentFailureNotice: admitted auto,
// failed, that input its only direct target, and no explicit action.
type ResidentFailureReporter interface {
	ResidentFailureNotice(ctx context.Context, inputKey string) (bool, error)
}

// residentFailureNotice is fixed text: errors may hold private content.
const residentFailureNotice = "Execution failed. Check local diagnostics; no automatic replay was attempted."

// ResidentTarget is the exact Slack input an explicit Resident action answers.
// Epoch is the Resident epoch of the run that takes the action.
type ResidentTarget struct {
	InputKey, Conversation string
	Epoch                  int64
}

// ErrResidentTarget refuses an explicit Resident action; nothing was queued.
var ErrResidentTarget = errors.New("Resident Slack target refused")

// finishResident records a Resident turn's transport outcome. It posts only a
// completed run's final the engine decided to post, or the fixed failure notice
// a failed auto run owes its input; never a placeholder or error text.
func (s *Service) finishResident(ctx context.Context, q queued, respondErr error) error {
	switch {
	case errors.Is(respondErr, input.ErrResidentFenced):
		return s.ledger.finishParts(ctx, q, "ignored", nil, true)
	case respondErr != nil:
		s.warning("engine execution failed")
		parts, err := s.residentFailure(ctx, q)
		if err != nil {
			return err
		}
		return s.ledger.finishParts(ctx, q, "failed", parts, true)
	}
	parts, completed, err := s.residentParts(ctx, q)
	if err != nil {
		return err
	}
	if !completed {
		s.warning("Resident delivery decision missing; nothing was posted")
		return s.ledger.finishParts(ctx, q, "failed", nil, true)
	}
	return s.ledger.finishParts(ctx, q, "done", parts, true)
}

// residentParts asks the engine for the durable decision. A handler without the
// lookup gives no decision, which callers treat as nothing to post.
func (s *Service) residentParts(ctx context.Context, q queued) ([]string, bool, error) {
	poster, ok := s.handler.(ResidentFinalPoster)
	if !ok {
		return nil, false, nil
	}
	text, post, completed, err := poster.ResidentFinalPost(ctx, s.ledger.inputID(q.Seq))
	if err != nil || !completed || !post {
		return nil, completed, err
	}
	return SplitMarkdown(text), true, nil
}

// residentFailure returns the failure notice owed to q while its Resident epoch
// is still On, else nothing.
func (s *Service) residentFailure(ctx context.Context, q queued) ([]string, error) {
	reporter, ok := s.handler.(ResidentFailureReporter)
	if !ok {
		return nil, nil
	}
	owed, err := reporter.ResidentFailureNotice(ctx, s.ledger.inputID(q.Seq))
	if err != nil || !owed {
		return nil, err
	}
	if _, live, err := s.residentRoute(ctx, q); err != nil || !live {
		return nil, err
	}
	return []string{residentFailureNotice}, nil
}

// reconcileResident finishes an interrupted Resident input from the durable decision.
func (s *Service) reconcileResident(ctx context.Context, q queued, eligible bool) error {
	parts, completed, err := s.residentParts(ctx, q)
	if err != nil {
		return fmt.Errorf("Slack Resident delivery reconciliation: %w", err)
	}
	if completed {
		q.Recovered = true
		return s.ledger.finishParts(ctx, q, "done", parts, true)
	}
	if parts, err = s.residentFailure(ctx, q); err != nil {
		return fmt.Errorf("Slack Resident delivery reconciliation: %w", err)
	}
	if len(parts) > 0 {
		q.Recovered = true
		return s.ledger.finishParts(ctx, q, "failed", parts, true)
	}
	return s.replayUnstarted(ctx, q, eligible)
}

// ResidentReply queues text as an explicit reply in the thread of the target input.
// The state is queued, rejected (refused target), not_queued (nothing was written)
// or unknown (the outbox commit failed and may or may not have landed).
func (s *Service) ResidentReply(ctx context.Context, actionID string, t ResidentTarget, text string) (string, error) {
	parts := SplitMarkdown(text)
	if len(parts) == 0 {
		return actionStatus("", fmt.Errorf("%w: text required", ErrResidentTarget))
	}
	return actionStatus(s.residentAction(ctx, actionID, t, "post", parts))
}

// ResidentReact queues an explicit reaction to the target input message; states as ResidentReply.
func (s *Service) ResidentReact(ctx context.Context, actionID string, t ResidentTarget, reaction string) (string, error) {
	name, ok := emoji.Normalize(reaction)
	if !ok {
		return actionStatus("", fmt.Errorf("%w: unknown emoji %q", ErrResidentTarget, reaction))
	}
	return actionStatus(s.residentAction(ctx, actionID, t, "react", []string{name}))
}

// actionStatus names the outcome of an error that carries no state: a refused
// target is rejected, any other error left nothing in the outbox.
func actionStatus(state string, err error) (string, error) {
	switch {
	case state != "" || err == nil:
		return state, err
	case errors.Is(err, ErrResidentTarget):
		return "rejected", err
	default:
		return "not_queued", err
	}
}

type residentRow struct{ operation, channel, thread, ts, text string }

// residentAction queues one action under its unique ID. A repeated ID returns the
// transport state of its existing rows only when they carry the same content and target.
func (s *Service) residentAction(ctx context.Context, actionID string, t ResidentTarget, operation string, parts []string) (string, error) {
	if actionID == "" {
		return "", fmt.Errorf("%w: action ID required", ErrResidentTarget)
	}
	e, routeID, state, residentEpoch, err := s.residentInput(ctx, t.InputKey)
	if err != nil {
		return "", err
	}
	thread, ts := e.Thread, ""
	if thread == "" {
		thread = e.TS
	}
	if operation == "react" {
		if e.TS == "" {
			return "", fmt.Errorf("%w: input has no Slack message to react to", ErrResidentTarget)
		}
		thread, ts = "", e.TS
	}
	want := make([]residentRow, len(parts))
	for i, part := range parts {
		want[i] = residentRow{operation: operation, channel: e.Channel, thread: thread, ts: ts, text: part}
	}
	ingress, ok := s.handler.(ResidentHandler)
	if !ok {
		return "", fmt.Errorf("%w: no Resident ingress", ErrResidentTarget)
	}
	conversation, epoch, dm, _, err := ingress.ResidentIngress(ctx)
	if err != nil {
		return "", err
	}
	s.ledger.mu.Lock()
	defer s.ledger.mu.Unlock()
	tx, err := s.ledger.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	prefix := "resident/" + actionID + "/"
	existing, states, err := residentRows(ctx, tx, prefix)
	if err != nil {
		return "", err
	}
	if len(existing) > 0 {
		if !slices.Equal(existing, want) {
			return "", fmt.Errorf("%w: action %s already queued with other content or target", ErrResidentTarget, actionID)
		}
		return existingState(states), nil
	}
	var routeConversation string
	var routeEpoch int64
	err = tx.QueryRowContext(ctx, `SELECT conversation,resident_epoch FROM routes WHERE id=?`, routeID).Scan(&routeConversation, &routeEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: input has no route", ErrResidentTarget)
	}
	if err != nil {
		return "", err
	}
	var bound string
	err = tx.QueryRowContext(ctx, `SELECT route_id FROM aliases WHERE key=?`, threadKey(e)).Scan(&bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	switch {
	case e.Workspace != s.cfg.WorkspaceID:
		return "", fmt.Errorf("%w: other workspace", ErrResidentTarget)
	case e.Kind != "message" && e.Kind != "mention":
		return "", fmt.Errorf("%w: not a direct input", ErrResidentTarget)
	case state != "running" && state != "done" && state != "failed" && state != "interrupted":
		return "", fmt.Errorf("%w: input was not admitted (%s)", ErrResidentTarget, state)
	case routeConversation != t.Conversation || conversation != t.Conversation:
		return "", fmt.Errorf("%w: input belongs to another conversation", ErrResidentTarget)
	case t.Epoch <= 0 || routeEpoch != t.Epoch || residentEpoch != t.Epoch || epoch != t.Epoch:
		return "", fmt.Errorf("%w: input is from another Resident epoch", ErrResidentTarget)
	case bound != routeID:
		return "", fmt.Errorf("%w: thread is no longer bound to the Resident", ErrResidentTarget)
	case e.Direct && e.Thread == "" && !dm:
		return "", fmt.Errorf("%w: Resident DM routing is off", ErrResidentTarget)
	}
	for part, row := range want {
		if _, err = tx.ExecContext(ctx, `INSERT INTO outbox(id,channel,thread,text,operation,stream_ts,dedup_key) VALUES(?,?,?,?,?,?,?)`,
			newID(), row.channel, row.thread, row.text, row.operation, row.ts, prefix+strconv.Itoa(part)); err != nil {
			return "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return "unknown", err
	}
	return "queued", nil
}

// residentInput loads the inbox row named by a Slack input key of this ledger.
func (s *Service) residentInput(ctx context.Context, key string) (e inbound, routeID, state string, epoch int64, err error) {
	seq, ok := strings.CutPrefix(key, "slack:"+s.ledger.id+":")
	n, convErr := strconv.ParseInt(seq, 10, 64)
	if !ok || convErr != nil {
		return e, "", "", 0, fmt.Errorf("%w: not an input of this Slack ledger", ErrResidentTarget)
	}
	var body string
	err = s.ledger.db.QueryRowContext(ctx, `SELECT body,route_id,state,resident_epoch FROM inbox WHERE seq=?`, n).Scan(&body, &routeID, &state, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return e, "", "", 0, fmt.Errorf("%w: unknown input", ErrResidentTarget)
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), &e)
	}
	return e, routeID, state, epoch, err
}

func residentRows(ctx context.Context, tx *sql.Tx, prefix string) ([]residentRow, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT operation,channel,thread,stream_ts,text,state FROM outbox WHERE dedup_key>=? AND dedup_key<? ORDER BY CAST(substr(dedup_key,?) AS INTEGER)`, prefix, prefix+"\xff", len(prefix)+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []residentRow
	var states []string
	for rows.Next() {
		var r residentRow
		var state string
		if err = rows.Scan(&r.operation, &r.channel, &r.thread, &r.ts, &r.text, &state); err != nil {
			return nil, nil, err
		}
		out = append(out, r)
		states = append(states, state)
	}
	return out, states, rows.Err()
}

// existingState reports an already queued action in the states of a new one:
// unknown if any part's outcome is unknown, rejected if any part will not be
// sent, else queued (which includes parts already delivered).
func existingState(states []string) string {
	switch {
	case slices.Contains(states, "unknown"):
		return "unknown"
	case slices.Contains(states, "rejected"), slices.Contains(states, "cancelled"):
		return "rejected"
	}
	return "queued"
}

// residentReaction adds a queued reaction; one already present counts as
// accepted. A standard character queued before names were normalized is
// sent by its name.
func (s *Service) residentReaction(ctx context.Context, d delivery) (map[string]json.RawMessage, error) {
	name := d.Text
	if normal, ok := emoji.Normalize(name); ok {
		name = normal
	}
	_, err := s.api(ctx, "reactions.add", s.cfg.BotToken, map[string]any{"channel": d.Channel, "timestamp": d.StreamTS, "name": name})
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == "already_reacted" {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]json.RawMessage{"ts": json.RawMessage(strconv.Quote(d.StreamTS))}, nil
}
