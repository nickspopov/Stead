package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// InputReceipts distinguishes an active admitted input from a terminal one.
// Status is unknown when no durable input receipt exists.
type InputReceipts interface {
	InputReceipt(context.Context, string) (status, result string, err error)
}

// Steer is called only by an engine run at a tool-safe boundary. appendInput must
// only durably append to that run; it must not reenter the task service. The task
// transaction prevents a worker from simultaneously dispatching the same input.
func (s *Service) Steer(ctx context.Context, conversation string, appendInput func(inputKey, text string, source store.Source) error) (bool, error) {
	return s.steer(ctx, conversation, "", false, ignorePrimary(appendInput))
}

// SteerExcept requires the caller to hold the conversation's engine gate.
// A claimed work item cannot pass that gate, so it remains eligible unless it
// is the active run's own primary input. No dispatch mutex spans model work.
// appendInput also gets where the primary run's final text goes once it has
// absorbed that input (nil when the primary is not task work), since a
// steered input shares that final.
func (s *Service) SteerExcept(ctx context.Context, conversation, primaryInputKey string, appendInput func(inputKey, text string, source store.Source, primary *FinalDelivery) error) (bool, error) {
	return s.steer(ctx, conversation, primaryInputKey, true, appendInput)
}

func ignorePrimary(appendInput func(inputKey, text string, source store.Source) error) func(string, string, store.Source, *FinalDelivery) error {
	return func(key, text string, source store.Source, _ *FinalDelivery) error {
		return appendInput(key, text, source)
	}
}

func (s *Service) steer(ctx context.Context, conversation, primaryInputKey string, includeClaimed bool, appendInput func(inputKey, text string, source store.Source, primary *FinalDelivery) error) (bool, error) {
	// Absorb only work whose answer goes where the active run's answer goes
	// (a task run's destination, else the conversation's own, e.g. a Slack
	// turn); other work stays queued and runs as its own turn.
	active, err := s.destination(ctx, conversation)
	if err != nil {
		return false, err
	}
	// A fenced Resident absorbs nothing; a running one only its epoch's work.
	epoch, err := s.epoch(ctx, conversation, 0)
	if errors.Is(err, ErrFenced) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = s.expireHeartbeats(ctx, tx, time.Now().Add(-2*s.cfg.PollInterval).UnixNano()); err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,prompt,source FROM work WHERE conversation_id=? AND delivery_mode='steer' AND destination=? AND epoch=? AND (status='pending' OR (? AND status='running')) AND ('task:' || id)<>? ORDER BY created_ns,id LIMIT 32`, conversation, active, epoch, includeClaimed, primaryInputKey)
	if err != nil {
		return false, err
	}
	type item struct{ id, text, source string }
	inputs := []item{}
	for rows.Next() {
		var input item
		if err = rows.Scan(&input.id, &input.text, &input.source); err != nil {
			rows.Close()
			return false, err
		}
		inputs = append(inputs, input)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	for _, input := range inputs {
		source, err := rowSource(input.id, input.source)
		if err != nil {
			return false, err
		}
		// A run that absorbs input of another request is mixed: nothing it
		// causes from now on, including its own completion notice, is attributed.
		if origin := runOriginOf(ctx, conversation); origin != nil && origin.absorb(sourceOrigin(source)) {
			if _, err = tx.ExecContext(ctx, `UPDATE work SET source=json_remove(source,'$.origin_request_id') WHERE ('task:' || id)=? AND source<>''`, primaryInputKey); err != nil {
				return false, err
			}
		}
		// The absorbed input settles without a notice of its own, so the run that
		// answers it inherits the duty to notify the parent. notify_parent=2 marks a
		// run answering the parent's own message: a done notice, even when empty.
		if _, err = tx.ExecContext(ctx, `UPDATE work SET notify_parent=MAX(notify_parent,CASE WHEN (SELECT sender_id FROM work WHERE id=?)=(SELECT parent_id FROM agents WHERE id=?) THEN 2 ELSE 1 END) WHERE ('task:' || id)=? AND conversation_id=? AND EXISTS (SELECT 1 FROM work WHERE id=? AND notify_parent<>0)`, input.id, conversation, primaryInputKey, conversation, input.id); err != nil {
			return false, err
		}
		primary, ok, err := finalDelivery(ctx, tx, strings.TrimPrefix(primaryInputKey, "task:"))
		if err != nil {
			return false, err
		}
		var route *FinalDelivery
		if ok {
			route = &primary
		}
		if err = appendInput("task:"+input.id, input.text, source, route); err != nil {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work SET status='awaiting_response',started_ns=CASE WHEN started_ns=0 THEN ? ELSE started_ns END WHERE id=? AND status IN ('pending','running')`, time.Now().UnixNano(), input.id); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return len(inputs) > 0, nil
}

// reconcileSteering never calls Respond. It settles work against the active
// run's receipt, including a crash after engine append but before task commit.
func (s *Service) reconcileSteering(ctx context.Context, startup bool) error {
	reader, ok := s.cfg.Engine.(InputReceipts)
	if !ok {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,conversation_id,prompt,job_id,kind,watch_spec,status FROM work WHERE delivery_mode='steer' AND status IN ('pending','awaiting_response') ORDER BY created_ns LIMIT 256`)
	if err != nil {
		return err
	}
	type candidate struct {
		w      work
		status string
	}
	items := []candidate{}
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.w.id, &c.w.conv, &c.w.prompt, &c.w.jobID, &c.w.kind, &c.w.watchSpec, &c.status); err != nil {
			rows.Close()
			return err
		}
		items = append(items, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// A row without its receipt is reported and left untouched; it must not
	// block settling the rows behind it. Startup still fails closed on it.
	var missing error
	for _, c := range items {
		status, result, err := reader.InputReceipt(ctx, "task:"+c.w.id)
		if err != nil {
			return err
		}
		switch status {
		case "unknown":
			if c.status == "awaiting_response" {
				err = fmt.Errorf("tasks: steered work %s missing durable engine receipt", c.w.id)
				if startup {
					return err
				}
				missing = errors.Join(missing, err)
			}
			continue
		case "running":
			if startup {
				// Startup must recover engine runs before starting tasks; no unknown replay.
				status = "interrupted"
			} else {
				if _, err = s.db.ExecContext(ctx, `UPDATE work SET status='awaiting_response' WHERE id=? AND status='pending'`, c.w.id); err != nil {
					return err
				}
				continue
			}
		}
		if _, err = s.db.ExecContext(ctx, `UPDATE work SET status='awaiting_response' WHERE id=? AND status='pending'`, c.w.id); err != nil {
			return err
		}
		var cause error
		if status != "completed" {
			cause = fmt.Errorf("steered input run %s; effects may have occurred", status)
		}
		if engine, ok := s.cfg.Engine.(FailureNoteEngine); ok && status == "failed" {
			note, err := engine.FailureNote(ctx, "task:"+c.w.id)
			if err != nil {
				return err
			}
			if store.KnownFailure(note) {
				cause = fmt.Errorf("steered input run failed (%s); effects may have occurred", note)
			}
		}
		if err = s.finishState(ctx, c.w, result, cause, status == "interrupted", true); err != nil {
			return err
		}
		if c.w.jobID != "" {
			s.occurred(ctx, c.w.id)
		}
	}
	return missing
}
