package tasks

import (
	"context"
	"database/sql"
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
	// RunInputKey names the input that started the run holding this one, or ""
	// when that run started without a key.
	RunInputKey(context.Context, string) (string, error)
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
		if err = transferNotice(ctx, tx, input.id, conversation, primaryInputKey); err != nil {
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

// transferNotice: an absorbed input settles without a notice of its own, so the
// run that answers it inherits the duty to notify the parent. notify_parent=2
// marks a run answering the parent's own message: a done notice, even when empty.
func transferNotice(ctx context.Context, tx *sql.Tx, input, conversation, primaryInputKey string) error {
	_, err := tx.ExecContext(ctx, `UPDATE work SET notify_parent=MAX(notify_parent,CASE WHEN (SELECT sender_id FROM work WHERE id=?)=(SELECT parent_id FROM agents WHERE id=?) THEN 2 ELSE 1 END) WHERE ('task:' || id)=? AND conversation_id=? AND EXISTS (SELECT 1 FROM work WHERE id=? AND notify_parent<>0)`, input, conversation, primaryInputKey, conversation, input)
	return err
}

// absorbedBy is the key of the other input whose run took work id, or "".
func (s *Service) absorbedBy(ctx context.Context, id string) (string, error) {
	engine, ok := s.cfg.Engine.(InputReceipts)
	if !ok {
		return "", nil
	}
	primary, err := engine.RunInputKey(ctx, "task:"+id)
	if primary == "task:"+id {
		primary = ""
	}
	return primary, err
}

// adopt repeats the steering transaction that was lost after the engine stored
// input in primary's run. Only the call that moves input on from status has an
// effect.
func adopt(ctx context.Context, tx *sql.Tx, input, status, primary string) error {
	var conversation string
	err := tx.QueryRowContext(ctx, `UPDATE work SET status='awaiting_response',started_ns=CASE WHEN started_ns=0 THEN ? ELSE started_ns END WHERE id=? AND status=? RETURNING conversation_id`, time.Now().UnixNano(), input, status).Scan(&conversation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// The run's origin in memory may be gone; compare the stored ones as absorb does.
	const origin = `CASE WHEN source='' THEN '' ELSE COALESCE(json_extract(source,'$.origin_request_id'),json_extract(source,'$.request_id'),'') END`
	if _, err = tx.ExecContext(ctx, `UPDATE work SET source=json_remove(source,'$.origin_request_id') WHERE ('task:' || id)=? AND source<>'' AND `+origin+`<>(SELECT `+origin+` FROM work WHERE id=?)`, primary, input); err != nil {
		return err
	}
	return transferNotice(ctx, tx, input, conversation, primary)
}

func (s *Service) adoptInput(ctx context.Context, input, status, primary string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = adopt(ctx, tx, input, status, primary); err != nil {
		return err
	}
	return tx.Commit()
}

// lostInputs lists the pending inputs that the ended run of primary took.
func (s *Service) lostInputs(ctx context.Context, primary work) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM work WHERE conversation_id=? AND delivery_mode='steer' AND status='pending' ORDER BY created_ns,id`, primary.conv)
	if err != nil {
		return nil, err
	}
	pending := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	lost := []string{}
	for _, id := range pending {
		run, err := s.absorbedBy(ctx, id)
		if err != nil {
			return nil, err
		}
		if run == "task:"+primary.id {
			lost = append(lost, id)
		}
	}
	return lost, nil
}

// adoptionError: a turn could not end because an input it took could not be
// adopted. Its work stays running, which keeps its notice and its conversation
// back, until retryUnsettled or the next start ends it.
type adoptionError struct{ error }

func (e adoptionError) Unwrap() error { return e.error }

// unsettledTurn is the outcome of a turn that ended with an adoptionError.
type unsettledTurn struct {
	w        work
	err      error
	shutdown bool
}

// retryUnsettled tries once per scheduler tick to record the ended turns that
// hold lost inputs. No worker waits for them and no model runs again.
func (s *Service) retryUnsettled(ctx context.Context) error {
	s.mu.Lock()
	turns := s.unsettled
	s.unsettled = nil
	s.mu.Unlock()
	var failed error
	for _, turn := range turns {
		err := s.finishState(ctx, turn.w, "", turn.err, turn.shutdown, false)
		if errors.Is(err, sql.ErrNoRows) {
			continue // deleted with its agent
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("steering turn %s: %w", turn.w.id, err))
			s.mu.Lock()
			s.unsettled = append(s.unsettled, turn)
			s.mu.Unlock()
			continue
		}
		if turn.w.jobID != "" {
			s.occurred(ctx, turn.w.id)
		}
		s.childStopped(ctx, turn.w)
	}
	return failed
}

const steeringPage = 256

// steeringSweep is a pass over the steered work that is open when it begins, in
// (created_ns,id) order; last bounds it, so later arrivals cannot prolong it.
type steeringSweep struct {
	createdNS int64
	id        string
	last      int64 // rowid; 0 before the pass begins
}

type steeringCandidate struct {
	w         work
	status    string
	createdNS int64
}

func (s *Service) nextSteering(ctx context.Context, sweep *steeringSweep, statuses string) ([]steeringCandidate, error) {
	if sweep.last == 0 {
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid),0) FROM work`).Scan(&sweep.last); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,conversation_id,prompt,job_id,kind,watch_spec,status,created_ns FROM work WHERE delivery_mode='steer' AND status IN (`+statuses+`) AND (created_ns,id)>(?,?) AND rowid<=? ORDER BY created_ns,id LIMIT ?`, sweep.createdNS, sweep.id, sweep.last, steeringPage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []steeringCandidate{}
	for rows.Next() {
		var c steeringCandidate
		if err = rows.Scan(&c.w.id, &c.w.conv, &c.w.prompt, &c.w.jobID, &c.w.kind, &c.w.watchSpec, &c.status, &c.createdNS); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

// reconcileSteering never calls Respond. It settles work against the active
// run's receipt, including a crash after engine append but before task commit.
// Startup examines all of it, before the turns that took it are settled; a
// scheduler tick examines one page and the next tick goes on behind it.
func (s *Service) reconcileSteering(ctx context.Context, startup bool) error {
	reader, ok := s.cfg.Engine.(InputReceipts)
	if !ok {
		return nil
	}
	if startup {
		// Earlier releases let a worker claim an input whose steering was lost.
		var sweep steeringSweep
		for {
			items, err := s.nextSteering(ctx, &sweep, `'pending','awaiting_response','running','receipt_unknown'`)
			if err != nil {
				return err
			}
			if err = s.settleSteering(ctx, reader, items, &sweep, true); err != nil || len(items) < steeringPage {
				return err
			}
		}
	}
	failed := s.retryUnsettled(ctx)
	items, err := s.nextSteering(ctx, &s.sweep, `'pending','awaiting_response'`)
	if err != nil {
		return errors.Join(failed, err)
	}
	err = s.settleSteering(ctx, reader, items, &s.sweep, false)
	if len(items) < steeringPage && (len(items) == 0 || s.sweep.id == items[len(items)-1].w.id) {
		s.sweep = steeringSweep{}
	}
	return errors.Join(failed, err)
}

// settleSteering moves sweep past each row it examines, so a row that fails is
// not tried again before the rows behind it.
func (s *Service) settleSteering(ctx context.Context, reader InputReceipts, items []steeringCandidate, sweep *steeringSweep, startup bool) error {
	// A row without its receipt, or one that cannot be adopted, is reported and
	// left untouched; it must not block settling the rows behind it. Startup
	// still fails closed on it.
	var skipped error
	for _, c := range items {
		sweep.createdNS, sweep.id = c.createdNS, c.w.id
		status, result, err := reader.InputReceipt(ctx, "task:"+c.w.id)
		if err != nil {
			return err
		}
		if status != "unknown" && c.status != "awaiting_response" {
			primary, err := s.absorbedBy(ctx, c.w.id)
			if err != nil {
				return err
			}
			if c.status != "pending" && !strings.HasPrefix(primary, "task:") {
				continue // recoverExecutions and Start settle claimed work
			}
			if err = s.adoptInput(ctx, c.w.id, c.status, primary); err != nil {
				err = fmt.Errorf("tasks: steered work %s: %w", c.w.id, err)
				if startup {
					return err
				}
				skipped = errors.Join(skipped, err)
				continue
			}
		}
		switch status {
		case "unknown":
			if c.status == "awaiting_response" {
				err = fmt.Errorf("tasks: steered work %s missing durable engine receipt", c.w.id)
				if startup {
					return err
				}
				skipped = errors.Join(skipped, err)
			}
			continue
		case "running":
			if startup {
				// Startup must recover engine runs before starting tasks; no unknown replay.
				status = "interrupted"
			} else {
				continue
			}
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
	return skipped
}
