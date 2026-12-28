package tasks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

type execution struct {
	conv   string
	cancel context.CancelFunc
}

// HostStopEngine reports the note of a run the host stopped (step limit, goal
// pause); a host-event turn posts that note instead of its final text.
type HostStopEngine interface {
	HostStopNote(ctx context.Context, inputKey string) (string, error)
}

// HostChildEngine owns children the host starts for itself, such as the
// background reflector. Their turns never notify the parent: notifyParents
// consumes the notice and calls SettleHostChildren after commit. If interrupted
// between the two, the engine reconciles at the next root turn or settings call.
type HostChildEngine interface {
	HostChild(ctx context.Context, child string) (bool, error)
	SettleHostChildren(ctx context.Context) error
}

// FailureNoteEngine reports the store Failure label of a failed run, or "".
type FailureNoteEngine interface {
	FailureNote(ctx context.Context, inputKey string) (string, error)
}

type work struct {
	id, conv, prompt, jobID, kind, watchSpec string
	epoch                                    int64
}

// LastError reports the latest background persistence/delivery failure, also
// retained on the occurrence for delivery failures. A failed poll is retried.
func (s *Service) LastError() error { s.mu.Lock(); defer s.mu.Unlock(); return s.lastError }
func (s *Service) report(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	s.mu.Lock()
	s.lastError = err
	s.mu.Unlock()
}
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (s *Service) scheduler(ctx context.Context) {
	for {
		if err := s.reconcileSteering(ctx, false); err != nil {
			s.report(fmt.Errorf("tasks steering: %w", err))
		}
		if err := s.notifyParents(ctx); err != nil {
			s.report(fmt.Errorf("tasks parent notification: %w", err))
		}
		if err := s.wakeWaiting(ctx); err != nil {
			s.report(fmt.Errorf("tasks waiting children: %w", err))
		}
		if err := s.admitDue(ctx, time.Now()); err != nil {
			s.report(fmt.Errorf("tasks schedule: %w", err))
		}
		if !wait(ctx, s.cfg.PollInterval) {
			return
		}
	}
}

// residentHeartbeats is queued Resident heartbeat work. A Resident heartbeat is
// best effort: one not dispatched within two scheduler ticks of admission, for
// example behind a busy turn or across host sleep, is skipped, never run late.
const residentHeartbeats = `status='pending' AND epoch>0 AND job_id<>'' AND CASE WHEN source='' THEN '' ELSE json_extract(source,'$.job_kind') END='heartbeat'`

const heartbeatExpired = "heartbeat not dispatched in time; skipped"

// expireHeartbeats is the first statement of its transaction, so the write
// lock it takes keeps a concurrent claim or steer from taking the same row.
func (s *Service) expireHeartbeats(ctx context.Context, tx *sql.Tx, admittedBefore int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE work SET status='skipped',error=?,finished_ns=? WHERE `+residentHeartbeats+` AND created_ns<?`, heartbeatExpired, time.Now().UnixNano(), admittedBefore)
	return err
}

// Admission and advancement of the next due time are one SQLite transaction.
func (s *Service) admitDue(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.expireHeartbeats(ctx, tx, now.Add(-2*s.cfg.PollInterval).UnixNano()); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,prompt,conversation_id,destination,timezone,missed_policy,interval_ns,next_ns,kind,cron,watch_spec,delivery_mode FROM jobs WHERE enabled=1 AND cancelled=0 AND next_ns<=? ORDER BY next_ns LIMIT 256`, now.UnixNano())
	if err != nil {
		return err
	}
	type due struct {
		id, name, prompt, conv, destination, zone, missed, kind, cron, watch, deliveryMode string
		interval, next                                                                     int64
	}
	jobs := []due{}
	admitted := []string{}
	for rows.Next() {
		var j due
		if err = rows.Scan(&j.id, &j.name, &j.prompt, &j.conv, &j.destination, &j.zone, &j.missed, &j.interval, &j.next, &j.kind, &j.cron, &j.watch, &j.deliveryMode); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, j := range jobs {
		enabled := true
		var next time.Time
		switch j.kind {
		case "once":
			enabled = false
			next = time.Unix(0, j.next)
		case "cron":
			sched, parseErr := parseCron(j.cron, j.zone)
			if parseErr != nil {
				return parseErr
			}
			next = sched.Next(now)
			if next.IsZero() {
				enabled = false
				next = time.Unix(0, j.next)
			}
		default:
			// Advance from the persisted phase, not from the poll time. Missed runs
			// coalesce into one admission, even after a long host sleep.
			step := (now.UnixNano()-j.next)/j.interval + 1
			next = time.Unix(0, j.next+step*j.interval)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET next_ns=?,enabled=? WHERE id=?`, next.UnixNano(), enabled, j.id); err != nil {
			return err
		}
		// An occurrence due while its Resident is fenced, or due before it last
		// turned On, is skipped, never kept for later: turning On starts no backlog.
		epoch, err := s.epoch(ctx, j.conv, j.next)
		fenced := errors.Is(err, ErrFenced)
		if err != nil && !fenced {
			return err
		}
		status, reason := "pending", ""
		grace := s.cfg.MisfireGrace
		if epoch > 0 && j.kind == "heartbeat" {
			// A Resident heartbeat admitted later than two scheduler ticks after
			// its earliest outstanding deadline (host sleep, restart) is missed.
			grace = 2 * s.cfg.PollInterval
		}
		if j.missed == "skip" && now.Sub(time.Unix(0, j.next)) > grace {
			status, reason = "skipped", "missed occurrence skipped"
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work WHERE job_id=? AND status IN ('pending','running','cancelling','receipt_unknown','awaiting_response')`, j.id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			status, reason = "skipped", "overlap skipped"
		}
		if fenced {
			status, reason = "skipped", fencedError
		}
		// The label is added to the admitted occurrence, never to the stored job
		// spec, so jobs.update cannot label a prompt twice.
		kind, prompt := "engine", "[job "+LabelName(j.name)+"]\n\n"+j.prompt
		switch j.kind {
		case "watch":
			kind, prompt = "watch", j.prompt
		case "heartbeat":
			prompt = "[heartbeat " + LabelName(j.name) + "]\n\n" + j.prompt
		}
		source := store.Source{Kind: "job", ID: j.id, Name: j.name, JobKind: j.kind}
		occurrence := id()
		admitted = append(admitted, occurrence)
		// A child's own job results stay in the child conversation; they never wake the parent.
		if _, err = tx.ExecContext(ctx, `INSERT INTO work(id,conversation_id,job_id,prompt,status,error,scheduled_ns,created_ns,destination,kind,watch_spec,delivery_mode,source,epoch) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, occurrence, j.conv, j.id, prompt, status, reason, j.next, now.UnixNano(), j.destination, kind, j.watch, j.deliveryMode, encodeSource(source), epoch); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, occurrence := range admitted {
		s.occurred(ctx, occurrence)
	}
	return nil
}

// occurred reports a job occurrence's committed state to Config.JobOccurred.
func (s *Service) occurred(ctx context.Context, occurrenceID string) {
	if s.cfg.JobOccurred == nil {
		return
	}
	var o Occurrence
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT id,job_id,conversation_id,status,result,error,delivery_status,delivery_error,scheduled_ns FROM work WHERE id=?`, occurrenceID).Scan(&o.ID, &o.JobID, &o.ConversationID, &o.Status, &o.Result, &o.Error, &o.DeliveryStatus, &o.DeliveryError, &at)
	if err != nil {
		s.report(fmt.Errorf("tasks job occurrence %s: %w", occurrenceID, err))
		return
	}
	o.ScheduledAt = time.Unix(0, at)
	s.cfg.JobOccurred(ctx, o)
}

// childStopped reports claimed work that ended cancelled to Config.ChildStopped.
func (s *Service) childStopped(ctx context.Context, w work) {
	if s.cfg.ChildStopped == nil {
		return
	}
	var parent string
	err := s.db.QueryRowContext(ctx, `SELECT a.parent_id FROM work w JOIN agents a ON a.id=w.conversation_id WHERE w.id=? AND w.status='cancelled'`, w.id).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		s.report(fmt.Errorf("tasks stopped child %s: %w", w.conv, err))
		return
	}
	s.cfg.ChildStopped(parent, w.conv)
}

// coordinationWork is parent-notice work, host-event resumed work such as
// [bash-done] (not a new session's first prompt), or work for a conversation
// waiting on active children. A reserved lane claims only this work, so long
// child turns holding every general worker cannot starve it.
const coordinationWork = ` AND ((p.kind<>'a2a' AND p.dedup_key LIKE 'completion:%') OR (p.sender_id='' AND p.job_id='' AND p.kind='engine' AND p.dedup_key NOT LIKE 'session-create:%') OR EXISTS (SELECT 1 FROM agents c WHERE c.parent_id=p.conversation_id AND (c.status IN ('pending','running') OR c.deferred_work<>'')))`

const coordinationPriority = `CASE WHEN p.kind<>'a2a' AND p.dedup_key LIKE 'completion:%' THEN 0 WHEN EXISTS (SELECT 1 FROM agents c WHERE c.parent_id=p.conversation_id AND (c.status IN ('pending','running') OR c.deferred_work<>'')) THEN 1 ELSE 2 END,`

func (s *Service) claim(ctx context.Context) (work, error) { return s.claimLane(ctx, false) }

func (s *Service) claimLane(ctx context.Context, coordination bool) (work, error) {
	// Avoid planning the lane and coordination joins on every idle worker tick.
	var ready int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM work WHERE status='pending' LIMIT 1`).Scan(&ready); err != nil {
		return work{}, err
	}
	lane, priority := "", ""
	if coordination {
		// Parent notices first, then coordinators of active children, then host events,
		// so a resumed leaf turn never delays a pending notice.
		lane, priority = coordinationWork, coordinationPriority
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return work{}, err
	}
	defer tx.Rollback()
	if err = s.expireHeartbeats(ctx, tx, time.Now().Add(-2*s.cfg.PollInterval).UnixNano()); err != nil {
		return work{}, err
	}
	var w work
	// A busy retry rejoins at its availability time, behind already-ready work
	// but ahead of later arrivals. Fresh work keeps its creation-time priority.
	err = tx.QueryRowContext(ctx, `SELECT p.id,p.conversation_id,p.prompt,p.job_id,p.kind,p.watch_spec,p.epoch FROM work p WHERE p.status='pending' AND p.available_ns<=? AND NOT EXISTS (SELECT 1 FROM work r WHERE r.status IN ('running','cancelling','receipt_unknown') AND ((p.conversation_id<>'' AND r.conversation_id=p.conversation_id) OR (p.job_id<>'' AND r.job_id=p.job_id)))`+lane+` ORDER BY `+priority+`MAX(p.created_ns,p.available_ns),p.created_ns,p.id LIMIT 1`, time.Now().UnixNano()).Scan(&w.id, &w.conv, &w.prompt, &w.jobID, &w.kind, &w.watchSpec, &w.epoch)
	if errors.Is(err, sql.ErrNoRows) {
		if commitErr := tx.Commit(); commitErr != nil {
			return w, commitErr
		}
	}
	if err != nil {
		return w, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work SET status='running',started_ns=CASE WHEN started_ns=0 THEN ? ELSE started_ns END WHERE id=?`, time.Now().UnixNano(), w.id); err != nil {
		return w, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='running',error='' WHERE id=? AND status<>'cancelled'`, w.conv); err != nil {
		return w, err
	}
	return w, tx.Commit()
}
func (s *Service) worker(ctx context.Context, coordination bool) {
	for {
		if ctx.Err() != nil {
			return
		}
		w, err := s.claimLane(ctx, coordination)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				s.report(fmt.Errorf("tasks claim: %w", err))
			}
			if !wait(ctx, s.cfg.PollInterval) {
				return
			}
			continue
		}
		s.execute(ctx, w)
	}
}
func (s *Service) execute(ctx context.Context, w work) {
	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.active[w.id] = execution{conv: w.conv, cancel: cancel}
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); delete(s.active, w.id); s.mu.Unlock() }()
	defer s.childStopped(context.WithoutCancel(ctx), w)
	// Cancellation can win between the durable claim and active registration.
	var status, destination, rawSource string
	if err := s.db.QueryRowContext(runCtx, `SELECT status,destination,source FROM work WHERE id=?`, w.id).Scan(&status, &destination, &rawSource); err != nil {
		s.finish(context.WithoutCancel(ctx), w, "", err, ctx.Err() != nil)
		return
	}
	if status == "cancelling" {
		s.finish(context.WithoutCancel(ctx), w, "", context.Canceled, false)
		return
	}
	if status != "running" {
		return
	}
	source, err := decodeSource(rawSource)
	if err != nil {
		s.finish(context.WithoutCancel(ctx), w, "", err, false)
		return
	}
	runCtx = withRunOrigin(WithRunDestination(runCtx, w.conv, destination), w.conv, source)
	runCtx = context.WithValue(runCtx, runEpochKey{}, runEpoch{w.conv, w.epoch})
	var result string
	if w.kind == "watch" {
		var spec WatchSpec
		// Watches run without entering the engine's conversation gate.
		if err = s.RequireCurrentFence(runCtx, w.conv); err == nil {
			err = json.Unmarshal([]byte(w.watchSpec), &spec)
		}
		if err == nil {
			observer := s.cfg.Observe
			if observer == nil {
				observer = observeWatch
			}
			result, err = observer(runCtx, spec)
			if len(result) > 1<<20 {
				result = ""
				err = errors.New("tasks: observed state exceeds 1MiB")
			}
		}
	} else if w.kind != "engine" && w.kind != "a2a" {
		err = errors.New("tasks: unsupported work kind " + w.kind)
	} else {
		if engine, ok := s.cfg.Engine.(NonblockingEngine); ok {
			var started bool
			result, started, err = engine.TryRespondInput(runCtx, w.conv, "task:"+w.id, w.prompt)
			if !started && err == nil {
				s.report(s.requeueBusy(context.WithoutCancel(ctx), w))
				return
			}
		} else if recoverable, ok := s.cfg.Engine.(RecoverableEngine); ok {
			result, err = recoverable.RespondInput(runCtx, w.conv, "task:"+w.id, w.prompt)
		} else {
			result, err = s.cfg.Engine.Respond(runCtx, w.conv, w.prompt)
		}
	}
	if errors.Is(err, ErrFenced) {
		s.finishFenced(context.WithoutCancel(ctx), w)
		return
	}
	if err == nil && runCtx.Err() != nil {
		err = runCtx.Err()
	}
	// A committed answer wins over a lost/cancelled return acknowledgement.
	if err != nil && (w.kind == "engine" || w.kind == "a2a") {
		if recoverable, ok := s.cfg.Engine.(RecoverableEngine); ok {
			known, completed, lookupErr := recoverable.CompletedResponse(context.WithoutCancel(ctx), "task:"+w.id)
			if lookupErr != nil {
				s.report(fmt.Errorf("tasks engine receipt %s: %w", w.id, lookupErr))
				if ctx.Err() != nil {
					return // the next start decides
				}
				// Preserve an unresolved interruption for startup receipt reconciliation,
				// rather than finalizing failure and losing a potentially committed answer.
				s.report(s.deferReceipt(context.WithoutCancel(ctx), w, lookupErr))
				return
			} else if completed {
				result, err = known, nil
			}
		}
	}
	s.finish(context.WithoutCancel(ctx), w, result, err, ctx.Err() != nil)
}

// requeueUnstored puts claimed work back in its place in the queue when the
// host ended before the engine stored its input: without a receipt no model
// ran, so nothing can happen twice. A start does so once per work, so that an
// input that ends the host itself is not tried at every start.
func (s *Service) requeueUnstored(ctx context.Context, w work, startup bool) (bool, error) {
	engine, ok := s.cfg.Engine.(InputReceipts)
	if !ok || w.kind != "engine" && w.kind != "a2a" {
		return false, nil
	}
	if status, _, err := engine.InputReceipt(ctx, "task:"+w.id); err != nil || status != "unknown" {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, `UPDATE work SET status='pending',started_ns=0,error='',requeued=MAX(requeued,?) WHERE id=? AND status IN ('running','receipt_unknown') AND (NOT (? AND requeued) OR (`+fromDeleted+`))`, startup, w.id, startup)
	if err != nil {
		return false, err
	}
	if n, err := updated.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending',error='' WHERE id=? AND status IN ('running','interrupted')`, w.conv); err != nil {
		return false, err
	}
	withdrawn, err := tx.ExecContext(ctx, `DELETE FROM work WHERE id=? AND `+fromDeleted, w.id)
	if err != nil {
		return false, err
	}
	if n, err := withdrawn.RowsAffected(); err != nil {
		return false, err
	} else if n > 0 {
		if err = settleIdle(ctx, tx); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// A busy conversation must not occupy a worker needed by its own children.
// Delay this item only; immediately claim other ready work rather than sleeping
// the whole worker or repeatedly choosing the same oldest busy parent.
// A message whose sender was deleted meanwhile is withdrawn instead. The busy
// run may have taken it; when its receipt cannot be read, it ends cancelled.
func (s *Service) requeueBusy(ctx context.Context, w work) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	var deleted bool
	if err = tx.QueryRowContext(ctx, `UPDATE work SET finished_ns=CASE WHEN status='cancelling' THEN ? ELSE finished_ns END,status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'pending' END,available_ns=?,started_ns=0 WHERE id=? AND status IN ('running','cancelling') RETURNING status,`+fromDeleted, time.Now().UnixNano(), time.Now().Add(s.cfg.PollInterval).UnixNano(), w.id).Scan(&status, &deleted); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status='running'`, w.conv); err != nil {
		return err
	}
	if status == "pending" && deleted {
		if receiptErr := s.withdraw(ctx, tx, w.id); receiptErr != nil {
			s.report(fmt.Errorf("tasks deleted sender's message %s: %w", w.id, receiptErr))
			if _, err = tx.ExecContext(ctx, `UPDATE work SET status='cancelled',error='sender deleted; whether a run took this message is unknown',finished_ns=? WHERE id=?`, time.Now().UnixNano(), w.id); err != nil {
				return err
			}
		}
	}
	if status == "cancelled" || deleted {
		if err = settleIdle(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) finish(ctx context.Context, w work, result string, runErr error, shutdown bool) {
	if shutdown && runErr != nil {
		requeued, err := s.requeueUnstored(ctx, w, false)
		s.report(err)
		if requeued || err != nil {
			return // undecided work stays running; the next start decides
		}
	}
	err := s.finishState(ctx, w, result, runErr, shutdown, false)
	s.report(err)
	if errors.As(err, new(adoptionError)) {
		s.mu.Lock()
		s.unsettled = append(s.unsettled, unsettledTurn{w, runErr, shutdown})
		s.mu.Unlock()
	}
	if err == nil && w.jobID != "" {
		s.occurred(ctx, w.id)
	}
}
func (s *Service) finishState(ctx context.Context, w work, result string, runErr error, shutdown, recovery bool) (err error) {
	status, errText := "completed", ""
	if runErr != nil {
		status = "failed"
		errText = runErr.Error()
		if shutdown {
			status = "interrupted"
			errText = "execution interrupted; effects may have occurred"
		}
	}
	stopNote := ""
	if engine, ok := s.cfg.Engine.(HostStopEngine); ok && runErr == nil && w.kind != "watch" {
		var err error
		if stopNote, err = engine.HostStopNote(ctx, "task:"+w.id); err != nil {
			return err
		}
	}
	commands := false
	if engine, ok := s.cfg.Engine.(CommandEngine); ok && runErr == nil && w.kind != "watch" {
		_, child, err := s.Parent(ctx, w.conv)
		if err == nil && child {
			commands, err = engine.CommandsUnsettled(ctx, w.conv)
		}
		if err != nil {
			return err
		}
	}
	// A lost steering commit fails its run. The inputs that run took are adopted
	// with its end, so its notice never leaves without their duty and origin.
	var lost []string
	if runErr != nil && w.kind != "watch" {
		if lost, err = s.lostInputs(ctx, w); err != nil {
			return adoptionError{err}
		}
		if len(lost) > 0 {
			defer func() {
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					err = adoptionError{err}
				}
			}()
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current, destination, sender, key string
	if err = tx.QueryRowContext(ctx, `SELECT status,destination,sender_id,COALESCE(dedup_key,'') FROM work WHERE id=?`, w.id).Scan(&current, &destination, &sender, &key); err != nil {
		return err
	}
	if current == "cancelling" {
		if _, err = tx.ExecContext(ctx, `UPDATE work SET status='cancelled',finished_ns=? WHERE id=?`, time.Now().UnixNano(), w.id); err != nil {
			return err
		}
		return tx.Commit()
	}
	if current != "running" && !(recovery && (current == "interrupted" || current == "receipt_unknown" || current == "awaiting_response")) {
		return nil
	}
	for _, input := range lost {
		if err = adopt(ctx, tx, input, "pending", "task:"+w.id); err != nil {
			return err
		}
	}
	// A steered input shares the primary run's final answer. Its original run
	// owner delivers that answer; settling this receipt must not post it again.
	deliver := destination != "" && current != "awaiting_response"
	deliveryText := result
	if w.kind == "watch" && shutdown {
		// Shutdown can race a successful observation. Never deliver or retain its payload.
		result, deliveryText, deliver = "", "", false
	} else if w.kind == "watch" {
		var prior, spec string
		var initialized bool
		if err = tx.QueryRowContext(ctx, `SELECT watch_state,watch_initialized,watch_spec FROM jobs WHERE id=?`, w.jobID).Scan(&prior, &initialized, &spec); err != nil {
			return err
		}
		var target WatchSpec
		_ = json.Unmarshal([]byte(w.watchSpec), &target)
		state, baseline := result, result
		notify := true
		if runErr != nil {
			encoded, _ := json.Marshal(map[string]string{"observation_error": errText})
			state, baseline, result = string(encoded), string(encoded), ""
		} else if target.Kind == "exec" {
			// Only the wake input needs stdout. Store a digest for comparisons and history.
			notify = result != "" || target.NotifyEmpty == nil || *target.NotifyEmpty
			baseline = fmt.Sprintf("%x", sha256.Sum256([]byte(state)))
			result = baseline
		}
		// Suppressing a wake must not suppress the baseline update below.
		initial := !initialized && (runErr != nil || target.NotifyInitial)
		changed := spec == w.watchSpec && notify && (initial || (initialized && prior != baseline))
		deliver = deliver && changed
		if spec == w.watchSpec {
			if _, err = tx.ExecContext(ctx, `UPDATE jobs SET watch_state=?,watch_initialized=1 WHERE id=?`, baseline, w.jobID); err != nil {
				return err
			}
		}
		if changed && target.Kind == "exec" && runErr == nil {
			encoded, _ := json.Marshal(watchExecState{Stdout: state})
			state = string(encoded)
		}
		deliveryText = fmt.Sprintf("[watch %s]\n%s", strings.NewReplacer("\n", " ", "\r", " ").Replace(target.Target), state)
		// Only an observation error posts. A state change wakes the conversation
		// as a host event; the model decides whether the owner must see it.
		if changed && runErr == nil {
			deliver = false
			if w.conv != "" {
				now := time.Now().UnixNano()
				if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO work(id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns,destination,delivery_mode,source,epoch) VALUES(?,?,?,?,'pending',?,?,?,'follow_up',?,?)`, id(), w.conv, "watch:"+w.id, deliveryText, now, now, destination, encodeSource(store.Source{Kind: "host", Event: "watch", JobKind: "watch"}), w.epoch); err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status<>'running'`, w.conv); err != nil {
					return err
				}
			}
		}
		if target.Kind == "exec" && !deliver {
			deliveryText = ""
		}
	}
	// Owner input admitted through this queue (local API, session creation) keeps
	// its delivery; local API input has no destination (EnqueueWithMode). A host-event model turn (job, heartbeat, child notice, A2A
	// message, [bash-done], ...) posts no final text: the model sends what the
	// owner must see with slack.reply. Failures, watch observation errors and a
	// host stop note (step limit, goal pause) still post. Only a delivered row
	// carries the note: a child's parent notice keeps its full final text.
	if runErr == nil && !ownerInput(sender, w.jobID, key) && w.kind != "watch" {
		if deliver && stopNote != "" {
			deliveryText = stopNote
		} else {
			deliver = false
		}
	}
	deliveryStatus := ""
	if deliver {
		deliveryStatus = "pending"
	}
	notify, deferred, err := s.deferCompletion(ctx, tx, w, current, sender, status, commands)
	if err != nil {
		return err
	}
	// A steered input's answer belongs to the run that absorbed it; never notify twice.
	if _, err = tx.ExecContext(ctx, `UPDATE work SET notify_parent=CASE WHEN status='awaiting_response' THEN 0 WHEN ?>=0 THEN ? ELSE notify_parent END,notified=CASE WHEN ? THEN 1 ELSE notified END,status=?,result=?,error=?,delivery_status=?,delivery_text=?,finished_ns=?,
 failed_seq=CASE WHEN job_id<>'' AND ?='failed' THEN (SELECT COALESCE(MAX(f.failed_seq),0)+1 FROM work f WHERE f.conversation_id=work.conversation_id AND f.failed_seq>0) ELSE 0 END
 WHERE id=? AND status IN ('running','interrupted','receipt_unknown','awaiting_response')`, notify, notify, deferred, status, result, errText, deliveryStatus, deliveryText, time.Now().UnixNano(), status, w.id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status=CASE WHEN EXISTS(SELECT 1 FROM work WHERE conversation_id=? AND status='pending') THEN 'pending' ELSE ? END,result=?,error=? WHERE id=? AND status<>'cancelled'`, w.conv, status, result, errText, w.conv); err != nil {
		return err
	}
	return tx.Commit()
}

// queuedResults: a command exit or a descendant's notice is already admitted to
// the child's queue, other than the finishing work; the turn that handles the
// last of them reports the completion.
const queuedResults = `SELECT EXISTS (SELECT 1 FROM work WHERE conversation_id=? AND id<>? AND status='pending' AND ((kind<>'a2a' AND dedup_key LIKE 'completion:%') OR CASE WHEN source='' THEN 0 ELSE json_extract(source,'$.event')='bash-done' END))`

// deferCompletion decides a child turn's parent notice. A turn whose notice
// would be a completion, or any turn of a waiting child, that ends while the
// child's commands or children still run, or their results wait in its queue,
// sends nothing and leaves the child
// waiting (deferred=true). A waiting child's turn that ends with nothing
// running notifies its parent as a completion, even when empty (notify=2).
// A turn that answers the parent's message reaches it as an update (notify=3)
// while the child keeps waiting. notify=-1 keeps the work's own notice.
func (s *Service) deferCompletion(ctx context.Context, tx *sql.Tx, w work, current, sender, status string, commands bool) (notify int, deferred bool, err error) {
	var parent, waiting string
	var assigned int
	err = tx.QueryRowContext(ctx, `SELECT a.parent_id,a.deferred_work,w.notify_parent FROM work w JOIN agents a ON a.id=w.conversation_id WHERE w.id=? AND a.status<>'cancelled'`, w.id).Scan(&parent, &waiting, &assigned)
	if errors.Is(err, sql.ErrNoRows) || current == "awaiting_response" || w.kind == "watch" {
		return -1, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	completion := assigned != 0 && !noticeIsUpdate(sender, parent, assigned)
	if status == "completed" && (completion || waiting != "") {
		busy := commands
		if !busy {
			if err = tx.QueryRowContext(ctx, unsettledChildren, w.conv).Scan(&busy); err != nil {
				return 0, false, err
			}
		}
		if !busy {
			if err = tx.QueryRowContext(ctx, queuedResults, w.conv, w.id).Scan(&busy); err != nil {
				return 0, false, err
			}
		}
		if busy {
			_, err = tx.ExecContext(ctx, `UPDATE agents SET deferred_work=? WHERE id=?`, w.id, w.conv)
			// An answer to the parent's message (also one steered into this run)
			// is not deferred, only the completion.
			if assigned == 2 || (w.kind == "a2a" && sender == parent) {
				return 3, false, err
			}
			return -1, true, err
		}
	}
	if waiting == "" {
		return -1, false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE agents SET deferred_work='' WHERE id=?`, w.conv)
	return 2, false, err
}

func (s *Service) deliveries(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		d, err := s.claimDelivery(ctx)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				s.report(err)
			}
			if !wait(ctx, s.cfg.PollInterval) {
				return
			}
			continue
		}
		err = s.cfg.Deliver(ctx, d)
		state, last := "delivered", ""
		if err != nil {
			state = "pending"
			last = err.Error()
			s.report(fmt.Errorf("tasks delivery %s: %w", d.ID, err))
		}
		for {
			_, saveErr := s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE work SET delivery_status=?,delivery_error=?,delivery_after_ns=? WHERE id=? AND delivery_status='delivering'`, state, last, time.Now().Add(time.Second).UnixNano(), d.ID)
			if saveErr == nil {
				break
			}
			s.report(saveErr)
			// Retry only this acknowledgement, not the already performed delivery.
			if !wait(ctx, s.cfg.PollInterval) {
				return
			}
		}
	}
}
func (s *Service) claimDelivery(ctx context.Context) (Delivery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Delivery{}, err
	}
	defer tx.Rollback()
	var d Delivery
	if err = tx.QueryRowContext(ctx, `SELECT id,job_id,conversation_id,destination,CASE WHEN delivery_text<>'' THEN delivery_text ELSE result END,error FROM work WHERE delivery_status='pending' AND delivery_after_ns<=? ORDER BY created_ns LIMIT 1`, time.Now().UnixNano()).Scan(&d.ID, &d.JobID, &d.ConversationID, &d.Destination, &d.Text, &d.Error); err != nil {
		return d, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work SET delivery_status='delivering' WHERE id=?`, d.ID); err != nil {
		return d, err
	}
	return d, tx.Commit()
}

// pendingNotices selects the finished child turns whose notice is not yet admitted.
const pendingNotices = `FROM work w JOIN agents a ON a.id=w.conversation_id WHERE w.notify_parent<>0 AND w.notified=0 AND w.status IN ('completed','failed','interrupted') AND a.status<>'cancelled'`

// notifyParents is a transactional outbox into the same bounded execution queue.
// It also handles interrupted executions discovered during restart recovery.
func (s *Service) notifyParents(ctx context.Context) error {
	hostEngine, _ := s.cfg.Engine.(HostChildEngine)
	var hosts map[string]bool
	if hostEngine != nil {
		var err error
		if hosts, err = s.hostChildren(ctx, hostEngine); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT w.id,a.id,a.parent_id,a.name,w.status,CASE WHEN w.delivery_text<>'' THEN w.delivery_text ELSE w.result END,w.error,a.parent_destination,w.sender_id,w.notify_parent,w.source,a.deferred_work<>'',a.parent_epoch `+pendingNotices+` ORDER BY w.created_ns LIMIT 256`)
	if err != nil {
		return err
	}
	type notice struct {
		id, child, parent, name, status, result, err, destination, sender, source string
		notify                                                                    int
		waiting                                                                   bool
		epoch                                                                     int64
	}
	notices := []notice{}
	for rows.Next() {
		var n notice
		if err = rows.Scan(&n.id, &n.child, &n.parent, &n.name, &n.status, &n.result, &n.err, &n.destination, &n.sender, &n.notify, &n.source, &n.waiting, &n.epoch); err != nil {
			rows.Close()
			return err
		}
		notices = append(notices, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var settle bool
	for _, n := range notices {
		host, known := hosts[n.child]
		if hostEngine != nil && !known {
			// Finished after hostChildren ran: the next poll classifies it.
			continue
		}
		if host {
			if _, err = tx.ExecContext(ctx, `UPDATE work SET notified=1 WHERE id=?`, n.id); err != nil {
				return err
			}
			settle = true
			continue
		}
		// A child of a fenced parent, or of an earlier epoch of it, wakes
		// nobody; its result stays readable on the child.
		epoch, err := s.epoch(ctx, n.parent, 0)
		if err != nil && !errors.Is(err, ErrFenced) {
			return err
		}
		if err != nil || epoch != n.epoch {
			if _, err = tx.ExecContext(ctx, `UPDATE work SET notified=1 WHERE id=?`, n.id); err != nil {
				return err
			}
			continue
		}
		update := noticeIsUpdate(n.sender, n.parent, n.notify)
		// A host-event turn of the child that ended without text wakes nobody;
		// the kickoff completion always notifies, even when empty.
		if update && n.status == "completed" && strings.TrimSpace(n.result) == "" {
			if _, err = tx.ExecContext(ctx, `UPDATE work SET notified=1 WHERE id=?`, n.id); err != nil {
				return err
			}
			continue
		}
		prompt := fmt.Sprintf("[subagent-done %s]\n\nSubagent %q (%s) %s.\nResult:\n%s", LabelName(n.name), n.name, n.child, n.status, n.result)
		if update {
			// The status is the child's turn's, not its task's.
			still := ""
			if n.waiting {
				still = " Its task still runs (waiting on its commands or children); [subagent-done] follows when it ends."
			}
			prompt = fmt.Sprintf("[subagent-update %s]\n\nSubagent %q (%s) update: turn %s.%s\nResult:\n%s", LabelName(n.name), n.name, n.child, n.status, still, n.result)
		}
		var done store.Source
		if done, err = decodeSource(n.source); err != nil {
			return err
		}
		// Only a continuation carries its origin upward: input admitted
		// directly to the child does not belong to the parent's requests.
		source := store.Source{Kind: "subagent", ID: n.child, Name: n.name, Status: n.status, Update: update, OriginRequestID: done.OriginRequestID}
		if n.err != "" {
			prompt += "\nError: " + n.err
		}
		if n.status == "failed" {
			failures, countErr := providerFailures(ctx, tx, n.child)
			if countErr != nil {
				return countErr
			}
			if failures > 0 {
				prompt += fmt.Sprintf("\nThis child's provider failures in a row: %d.", failures)
			}
			if failures >= providerFailureLimit {
				prompt += " Do not resend: agents.send to it is rejected; spawn a replacement child with another model (agents.spawn model=...) or ask the owner."
			}
		}
		var nested, cancelled int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(CASE WHEN status='cancelled' THEN 1 END) FROM agents WHERE id=?`, n.parent).Scan(&nested, &cancelled); err != nil {
			return err
		}
		if cancelled == 0 {
			// A subagent parent reports its continuation upward, once per notice and
			// bounded by depth; only the root conversation answers the transport.
			destination := n.destination
			if nested != 0 {
				destination = ""
			}
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO work(id,sender_id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns,destination,notify_parent,source,delivery_mode,epoch) VALUES(?,?,?,?,?,'pending',?,?,?,?,?,'steer',?)`, id(), n.child, n.parent, "completion:"+n.id, prompt, time.Now().UnixNano(), time.Now().UnixNano(), destination, nested != 0, encodeSource(source), epoch); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status<>'running'`, n.parent); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work SET notified=1 WHERE id=?`, n.id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if settle {
		if err = hostEngine.SettleHostChildren(ctx); err != nil {
			s.report(fmt.Errorf("tasks host children: %w", err))
		}
	}
	return nil
}

// hostChildren classifies the children with pending notices before the
// notice transaction, since the engine may call back into Tasks.
func (s *Service) hostChildren(ctx context.Context, engine HostChildEngine) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT a.id `+pendingNotices)
	if err != nil {
		return nil, err
	}
	var children []string
	for rows.Next() {
		var child string
		if err = rows.Scan(&child); err != nil {
			rows.Close()
			return nil, err
		}
		children = append(children, child)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	hosts := make(map[string]bool, len(children))
	for _, child := range children {
		if hosts[child], err = engine.HostChild(ctx, child); err != nil {
			return nil, err
		}
	}
	return hosts, nil
}

// WaitEnded opens the host event that wakes a waiting child whose commands and
// children all ended, some without a completion event of their own.
const WaitEnded = "[host wait-ended]\n\nNothing you were waiting on is running any more, but some of it ended without a completion event (a command killed, stopped or lost in a host restart, or a child cancelled). Check what happened and finish the task."

// ownActiveWork: the agent's own admitted work has not finished.
const ownActiveWork = `EXISTS (SELECT 1 FROM work w WHERE w.conversation_id=a.id AND w.status IN ('pending','running','cancelling','receipt_unknown','awaiting_response'))`

// wakeWaiting wakes each idle waiting child that nothing will wake any more:
// none of its commands or children runs or has a completion event pending.
// The child's turn then ends with nothing running and notifies its parent.
func (s *Service) wakeWaiting(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.deferred_work FROM agents a WHERE a.deferred_work<>'' AND a.status NOT IN ('cancelled','deleted') AND NOT `+ownActiveWork)
	if err != nil {
		return err
	}
	type waiter struct{ id, work string }
	var waiters []waiter
	for rows.Next() {
		var w waiter
		if err = rows.Scan(&w.id, &w.work); err != nil {
			rows.Close()
			return err
		}
		waiters = append(waiters, w)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	engine, _ := s.cfg.Engine.(CommandEngine)
	for _, w := range waiters {
		busy, err := s.HasUnsettledChildren(ctx, w.id)
		if err == nil && !busy && engine != nil {
			busy, err = engine.CommandsUnsettled(ctx, w.id)
		}
		if err != nil {
			return err
		}
		if busy {
			continue
		}
		if err = s.wake(ctx, w.id, w.work); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) wake(ctx context.Context, agent, deferred string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	// Earlier releases deleted this row with its sender; that wake has no origin.
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT source FROM work WHERE id=? AND conversation_id=?`, deferred, agent).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	original, err := decodeSource(raw)
	if err != nil {
		return err
	}
	// A turn that ran meanwhile changed deferred_work or still owns work; the
	// guard keeps at most one live wake, so the key need not.
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO work(id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns,notify_parent,source) SELECT ?,a.id,?,?,'pending',?,?,1,? FROM agents a WHERE a.id=? AND a.deferred_work=? AND a.status NOT IN ('cancelled','deleted') AND NOT `+ownActiveWork, id(), "wait-ended:"+id(), WaitEnded, now, now, encodeSource(store.Source{Kind: "host", Event: "wait-ended", OriginRequestID: original.OriginRequestID}), agent, deferred)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status<>'running'`, agent); err != nil {
		return err
	}
	return tx.Commit()
}

// recoverExecutions reconciles engine receipts before marking unknown work
// interrupted. It never repeats an input the engine has stored.
func (s *Service) recoverExecutions(ctx context.Context) error {
	engine, ok := s.cfg.Engine.(RecoverableEngine)
	if !ok {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,conversation_id,prompt,job_id,kind,watch_spec,status FROM work WHERE status IN ('running','interrupted','receipt_unknown') AND kind<>'watch' ORDER BY created_ns`)
	if err != nil {
		return err
	}
	type candidate struct {
		work
		status string
	}
	candidates := []candidate{}
	for rows.Next() {
		var w candidate
		if err = rows.Scan(&w.id, &w.conv, &w.prompt, &w.jobID, &w.kind, &w.watchSpec, &w.status); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, w)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, w := range candidates {
		result, known, lookupErr := engine.CompletedResponse(ctx, "task:"+w.id)
		if lookupErr != nil {
			return fmt.Errorf("tasks recover engine receipt %s: %w", w.id, lookupErr)
		}
		if known {
			if err = s.finishState(ctx, w.work, result, nil, false, true); err != nil {
				return fmt.Errorf("tasks recover work %s: %w", w.id, err)
			}
		} else if w.status != "interrupted" {
			if _, err = s.requeueUnstored(ctx, w.work, true); err != nil {
				return fmt.Errorf("tasks requeue work %s: %w", w.id, err)
			}
		}
	}
	return nil
}

// deferReceipt is intentionally not terminal: it must not notify/deliver an
// apparent failure while the committed engine answer cannot yet be checked.
func (s *Service) deferReceipt(ctx context.Context, w work, cause error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE work SET finished_ns=CASE WHEN status='cancelling' THEN ? ELSE finished_ns END,status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'receipt_unknown' END,error=? WHERE id=? AND status IN ('running','cancelling')`, time.Now().UnixNano(), "engine receipt lookup failed: "+cause.Error(), w.id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='interrupted',error=? WHERE id=? AND status NOT IN ('cancelled','deleted')`, "engine receipt lookup failed: "+cause.Error(), w.conv); err != nil {
		return err
	}
	return tx.Commit()
}
