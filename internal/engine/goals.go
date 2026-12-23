package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

// The owner's side of goals. How a goal continues is in continual.go; nothing
// here starts or prolongs a run, except through an admitted input.
//
// Every change of a goal, its runtime and its record is checked and written
// under e.mu. A steering task transaction takes e.mu (storeInput), so nothing
// calls the task service while it holds e.mu.

var (
	// ErrGoalQueued refuses a goal while the message that sets another one waits.
	ErrGoalQueued = errors.New("another goal is already waiting to start here")
	// ErrGoalChanged: the goal an action names is no longer the unfinished one,
	// or its text is not the one that was edited.
	ErrGoalChanged = errors.New("the goal has changed meanwhile")
)

// ErrGoalActive refuses a goal that does not say it replaces the unfinished one.
type ErrGoalActive struct{ GoalID string }

func (e *ErrGoalActive) Error() string {
	return "this conversation already has a goal that is not reached"
}

// goalRecord is what clients show of a goal and the engine does not need. It
// is separate from the goal and its runtime, which older releases read
// strictly. A goal from before this record has none: its time and turns are
// unknown, not zero.
type goalRecord struct {
	GoalID string `json:"goalID"`
	SetBy  string `json:"setBy"`
	// Turns counts runs that worked on the goal; harness.Goal.Turns counts
	// model requests.
	Turns int64 `json:"turns"`
	// PausedAt is the start of the current pause, PausedNS the length of
	// earlier ones.
	PausedAt int64 `json:"pausedAt,omitempty"`
	PausedNS int64 `json:"pausedNS,omitempty"`
	Closed   bool  `json:"closed,omitempty"`
}

const (
	GoalSetByOwner = "owner"
	GoalSetByAgent = "agent"
)

// GoalRevision names the text of a goal, so an edit can say what it was made from.
func GoalRevision(objective string) string {
	sum := sha256.Sum256([]byte(objective))
	return hex.EncodeToString(sum[:8])
}

// record returns the record of g, nil when it has none.
func (e *Engine) goalRecord(ctx context.Context, id string, g *harness.Goal) (*goalRecord, error) {
	var record goalRecord
	if err := e.readContinual(ctx, continualKey("goal-view", id), &record); err != nil || record.GoalID != g.ID {
		return nil, err
	}
	return &record, nil
}

// goalStates are the state values of a goal runtime and, if the goal has one,
// its record with the pause that begins or ends with that runtime. A used up
// or unknown budget is a pause too.
func (e *Engine) goalStates(ctx context.Context, id string, g *harness.Goal, state goalRuntime) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	states := map[string]json.RawMessage{continualKey("goal", id): raw}
	record, err := e.goalRecord(ctx, id, g)
	if err != nil || record == nil {
		return states, err
	}
	now := time.Now().UnixNano()
	switch paused := state.Suspended != "" || g.TokenBudget > 0 && (state.UsageUnknown || g.TokensUsed >= g.TokenBudget); {
	case paused && record.PausedAt == 0:
		record.PausedAt = now
	case !paused && record.PausedAt != 0:
		record.PausedAt, record.PausedNS = 0, record.PausedNS+max(0, now-record.PausedAt)
	default:
		return states, nil
	}
	if raw, err = json.Marshal(record); err != nil {
		return nil, err
	}
	states[continualKey("goal-view", id)] = raw
	return states, nil
}

func (e *Engine) goalsChanged(id string) {
	e.observe(Event{Kind: EventSnapshotInvalidate, ConversationID: id, Sections: []string{"conversations"}})
}

// startGoal sets a goal with its record; more is stored in the same transaction.
func (e *Engine) startGoal(ctx context.Context, id string, spec harness.GoalSpec, setBy string, commit func(states map[string]json.RawMessage) error) (*harness.Goal, error) {
	view, err := e.Harness.View(id, false)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return view.GoalStart(ctx, spec, func(goal *harness.Goal, key string, document json.RawMessage) error {
		record, err := json.Marshal(goalRecord{GoalID: goal.ID, SetBy: setBy})
		if err != nil {
			return err
		}
		return commit(map[string]json.RawMessage{key: document, continualKey("goal-view", id): record})
	})
}

// createGoal is the agent's goals.create. While a goal of the owner waits to
// start, the agent sets none: the owner's would find it in its place.
func (e *Engine) createGoal(ctx context.Context, id, objective string, budget int64, userRequested bool) (*harness.Goal, error) {
	if !userRequested {
		return nil, errors.New("harness: goals require an explicit owner request")
	}
	e.goalMu.Lock()
	defer e.goalMu.Unlock()
	if queued, err := e.goalQueued(ctx, id); err != nil {
		return nil, err
	} else if queued {
		return nil, errors.New("harness: the owner has just set a goal here; it starts with the owner's message that waits")
	}
	g, err := e.startGoal(ctx, id, harness.GoalSpec{Objective: objective, TokenBudget: budget}, GoalSetByAgent, func(states map[string]json.RawMessage) error {
		return e.Store.PutStates(ctx, states)
	})
	if err == nil {
		e.sawGoal(ctx, g)
	}
	return g, err
}

// openInputs lists the admitted inputs of a conversation that no run has
// stored yet, and reports whether a stored one is still being answered.
func (e *Engine) openInputs(ctx context.Context, id string) (waiting []store.Source, answering bool, err error) {
	if e.Tasks == nil {
		return nil, false, nil
	}
	open, err := e.Tasks.OpenInputs(ctx, id)
	if err != nil {
		return nil, false, err
	}
	for _, item := range open {
		status, _, err := e.Store.InputReceipt(ctx, "task:"+item.ID)
		if err != nil {
			return nil, false, err
		}
		switch status {
		case "unknown":
			waiting = append(waiting, item.Source)
		case "running":
			answering = true
		}
	}
	return waiting, answering, nil
}

func (e *Engine) goalQueued(ctx context.Context, id string) (bool, error) {
	waiting, _, err := e.openInputs(ctx, id)
	for _, source := range waiting {
		if source.Goal {
			return true, nil
		}
	}
	return false, err
}

// ReserveGoal checks that an owner message may set text as the goal of a
// conversation, and keeps it so until release is called: the caller admits the
// message before that. The goal itself is created when a run stores the message
// (storeInput), so the one never exists without the other.
func (e *Engine) ReserveGoal(ctx context.Context, id, text, replaces string) (release func(), err error) {
	if e.Harness == nil {
		return nil, errors.New("harness unavailable")
	}
	spec := harness.GoalSpec{Objective: goalObjective(input.Neutralize(text), 0), Replaces: replaces}
	if err = harness.ValidObjective(spec.Objective); err != nil {
		return nil, err
	}
	e.goalMu.Lock()
	defer func() {
		if err != nil {
			e.goalMu.Unlock()
		}
	}()
	// In this order: a goal that leaves the queue meanwhile is the active one next.
	if queued, err := e.goalQueued(ctx, id); err != nil {
		return nil, err
	} else if queued {
		return nil, ErrGoalQueued
	}
	// All of the setting but the commit.
	fits := errors.New("fits")
	if _, err = e.startGoal(ctx, id, spec, GoalSetByOwner, func(map[string]json.RawMessage) error { return fits }); errors.Is(err, harness.ErrConflict) {
		_, g, readErr := e.activeGoal(ctx, id)
		if readErr != nil {
			return nil, readErr
		}
		active := &ErrGoalActive{}
		if g != nil {
			active.GoalID = g.ID
		}
		return nil, active
	} else if !errors.Is(err, fits) {
		return nil, err
	}
	return e.goalMu.Unlock, nil
}

// goalObjective is the owner's text of a message without the lines the host
// appended from hostAt on.
func goalObjective(text string, hostAt int) string {
	if hostAt > 0 && hostAt <= len(text) {
		text = text[:hostAt]
	}
	return strings.TrimSpace(text)
}

// errResumeObsolete: the goal of a resume message is paused again or gone.
var errResumeObsolete = errors.New("engine: the goal no longer waits for this resume")

// storeInput stores an input row through put; a message that sets a goal
// creates it in the same transaction, and one that resumes a goal is stored
// only while that goal can go on (errResumeObsolete). An input key that is
// stored already changes nothing, as without a goal.
func (e *Engine) storeInput(ctx context.Context, id, key string, message store.Message, put func(store.Message) error) error {
	resumes := "" // the resume request
	if message.Source.Event == eventGoalResume {
		resumes = message.Source.ID // "" in a message of an earlier release
	}
	if !message.Source.Goal && resumes == "" {
		return put(message)
	}
	if e.Harness == nil {
		return errors.New("harness unavailable")
	}
	if status, _, err := e.Store.InputReceipt(ctx, key); err != nil {
		return err
	} else if status != "unknown" {
		return put(message)
	}
	if resumes != "" {
		e.mu.Lock()
		defer e.mu.Unlock()
		var wake goalWake
		if err := e.readContinual(ctx, continualKey("goal-wake", id), &wake); err != nil {
			return err
		}
		if wake.ID != resumes {
			return errResumeObsolete // paused and resumed again since
		}
		g, state, err := e.requireGoal(ctx, id, wake.GoalID)
		if errors.Is(err, ErrGoalChanged) || err == nil && (state.Suspended != "" || e.goalOutOfBudget(id, g, state)) {
			return errResumeObsolete
		} else if err != nil {
			return err
		}
		return put(message)
	}
	spec := harness.GoalSpec{Objective: goalObjective(message.Text, message.Source.HostTextAt), Replaces: message.Source.GoalReplaces}
	_, err := e.startGoal(ctx, id, spec, GoalSetByOwner, func(states map[string]json.RawMessage) error {
		message.States = states
		return put(message)
	})
	if err != nil {
		return fmt.Errorf("set the goal of this message: %w", err)
	}
	e.goalsChanged(id)
	return nil
}

// countGoalTurn records that one more run worked on goalID.
func (e *Engine) countGoalTurn(ctx context.Context, id, goalID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	record, err := e.goalRecord(ctx, id, &harness.Goal{ID: goalID})
	if err != nil || record == nil {
		return err
	}
	record.Turns++
	return e.writeContinual(ctx, continualKey("goal-view", id), record)
}

// States of a goal for the owner.
const (
	GoalActive = "active"
	GoalPaused = "paused"
	// GoalIdle: the goal is active for the engine, but nothing works on it and
	// nothing that would wake the conversation is under way.
	GoalIdle    = "idle"
	GoalReached = "reached"
)

// Reasons of a paused or idle goal.
const (
	GoalReasonOwner       = "owner"       // paused by the owner
	GoalReasonStopped     = "stopped"     // the owner stopped the conversation
	GoalReasonStepLimit   = "step_limit"  // the run reached its limit of model steps
	GoalReasonBudget      = "budget"      // the token budget is used up, or its use is unknown
	GoalReasonWaiting     = "waiting"     // the agent ended its turn without reaching the goal
	GoalReasonScheduled   = "scheduled"   // the same, and a schedule, heartbeat or watch will wake it
	GoalReasonFailed      = "failed"      // the last run failed
	GoalReasonInterrupted = "interrupted" // the last run was cut off, for example by a restart
	suspendedByOwner      = "paused by owner"
	suspendedByStop       = "stopped by owner"
	suspendedAtStepLimit  = "model step limit reached"
)

// GoalView is the goal of a conversation as the owner sees it.
type GoalView struct {
	Goal          harness.Goal
	SetBy         string // "" when unknown
	State, Reason string
	// Known is false for a goal older than its record; Elapsed and Turns are
	// then not known. Elapsed is the time since the goal was set, until it was
	// reached and without its pauses.
	Known   bool
	Elapsed time.Duration
	Turns   int64
	// TokensPartial: some requests did not report their use.
	TokensPartial bool
}

// GoalView returns the unfinished goal of a conversation, or the reached one
// until the owner closes it; nil without either.
func (e *Engine) GoalView(ctx context.Context, id string) (*GoalView, error) {
	e.mu.Lock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status == "cancelled" {
		e.mu.Unlock()
		return nil, err
	}
	state, err := e.goalRuntime(ctx, id, g)
	var record *goalRecord
	if err == nil {
		record, err = e.goalRecord(ctx, id, g)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	view := &GoalView{Goal: *g, State: GoalActive, TokensPartial: state.UsageUnknown}
	if record != nil {
		end := time.Now()
		if g.CompletedAt != nil {
			end = *g.CompletedAt
		}
		if record.PausedAt != 0 {
			end = time.Unix(0, record.PausedAt)
		}
		view.SetBy, view.Known, view.Turns = record.SetBy, true, record.Turns
		view.Elapsed = max(0, end.Sub(g.CreatedAt)-time.Duration(record.PausedNS))
	}
	if g.Status == "completed" {
		if record == nil || record.Closed {
			return nil, nil
		}
		view.State, view.TokensPartial = GoalReached, state.UsageUnknown || state.InFlight
		return view, nil
	}
	// What is still to come is read before the latest run, so that work which
	// starts in between is seen as one or the other.
	waiting, answering, err := e.openInputs(ctx, id)
	if err != nil {
		return nil, err
	}
	_, run, err := e.Store.LatestRun(ctx, id)
	if err != nil {
		return nil, err
	}
	running := run == "running"
	view.TokensPartial = state.UsageUnknown || state.InFlight && !running
	if g.TokenBudget > 0 && (view.TokensPartial || g.TokensUsed >= g.TokenBudget) {
		view.State, view.Reason = GoalPaused, GoalReasonBudget
		return view, nil
	}
	if state.Suspended != "" {
		view.State = GoalPaused
		switch state.Suspended {
		case suspendedByOwner:
			view.Reason = GoalReasonOwner
		case suspendedAtStepLimit:
			view.Reason = GoalReasonStepLimit
		default:
			view.Reason = GoalReasonStopped
		}
		return view, nil
	}
	busy := running || answering || len(waiting) > 0
	if !busy {
		if busy, err = e.goalAwaitsWake(ctx, id); err != nil {
			return nil, err
		}
	}
	if !busy {
		view.State = GoalIdle
		switch run {
		case "completed":
			view.Reason = GoalReasonWaiting
			if e.Tasks != nil {
				if wakes, err := e.Tasks.HasEnabledJob(ctx, id); err != nil {
					return nil, err
				} else if wakes {
					view.Reason = GoalReasonScheduled
				}
			}
		case "failed":
			view.Reason = GoalReasonFailed
		default:
			view.Reason = GoalReasonInterrupted
		}
	}
	return view, nil
}

// requireGoal returns the runtime of the unfinished goal goalID. The caller holds e.mu.
func (e *Engine) requireGoal(ctx context.Context, id, goalID string) (*harness.Goal, goalRuntime, error) {
	_, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return nil, goalRuntime{}, err
	}
	if g == nil || g.ID != goalID || g.Status != "active" {
		return nil, goalRuntime{}, ErrGoalChanged
	}
	state, err := e.goalRuntime(ctx, id, g)
	return g, state, err
}

func (e *Engine) putGoalRuntime(ctx context.Context, id string, g *harness.Goal, state goalRuntime, more map[string]json.RawMessage) error {
	states, err := e.goalStates(ctx, id, g, state)
	if err != nil {
		return err
	}
	maps.Copy(states, more)
	return e.Store.PutStates(ctx, states)
}

// ownerGoal runs an owner's action on the goal goalID in any status. No Stop,
// Off or other change of the goal comes between its checks and its write. In
// the actions below receipt is the command's, stored with the effect.
func (e *Engine) ownerGoal(ctx context.Context, id, goalID string, act func(view *harness.View, g *harness.Goal) error) error {
	s := e.get(id)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.ResidentEpoch(ctx, id); err != nil {
		return err
	}
	view, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return err
	}
	if g == nil || g.ID != goalID {
		return ErrGoalChanged
	}
	if err = act(view, g); errors.Is(err, harness.ErrConflict) {
		return ErrGoalChanged
	}
	return err
}

// PauseOwnerGoal suspends the goal goalID, as goals.pause does. A run that is
// working finishes its turn. A paused goal stays as it is.
func (e *Engine) PauseOwnerGoal(ctx context.Context, id, goalID string, receipt map[string]json.RawMessage) error {
	err := e.ownerGoal(ctx, id, goalID, func(_ *harness.View, _ *harness.Goal) error {
		g, state, err := e.requireGoal(ctx, id, goalID)
		if err != nil {
			return err
		}
		if state.Suspended == "" {
			state.Suspended, state.ResumeIntent = suspendedByOwner, nil
		}
		return e.putGoalRuntime(ctx, id, g, state, receipt)
	})
	if err != nil {
		return err
	}
	return e.dropGoalResume(ctx, id)
}

// ResumeOwnerGoal lets the goal goalID go on now: the resume request that
// `stead goals resume` leaves for the next start is recorded and carried out
// here, so a crash between the two ends the same way. During a run its message
// is the next turn, so it does not matter whether the run has already decided
// to end. A goal that is worked on stays as it is.
func (e *Engine) ResumeOwnerGoal(ctx context.Context, id, goalID string, receipt map[string]json.RawMessage) error {
	view, err := e.GoalView(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case view == nil || view.Goal.ID != goalID || view.State == GoalReached:
		return ErrGoalChanged
	case view.Reason == GoalReasonBudget:
		return ErrGoalBudget
	case view.State == GoalActive:
		return e.Store.PutStates(ctx, receipt)
	}
	// A message from before the pause would be a second one.
	if err = e.dropGoalResume(ctx, id); err != nil {
		return err
	}
	if err = e.requestGoalResume(ctx, id, goalID, receipt); err != nil {
		return err
	}
	return e.FinishGoalResume(ctx, id)
}

// FinishGoalResume carries out a recorded resume request, if there is one.
func (e *Engine) FinishGoalResume(ctx context.Context, id string) error {
	return e.recoverGoalResume(ctx, id)
}

// EditOwnerGoal changes the text of the goal goalID, made from the text named
// by revision. Counters, budget and a pause stay.
func (e *Engine) EditOwnerGoal(ctx context.Context, id, goalID, revision, text string, receipt map[string]json.RawMessage) error {
	text = strings.TrimSpace(text)
	if err := harness.ValidObjective(text); err != nil {
		return err
	}
	return e.ownerGoal(ctx, id, goalID, func(view *harness.View, _ *harness.Goal) error {
		return view.GoalChange(ctx, goalID, func(g *harness.Goal) error {
			if GoalRevision(g.Objective) != revision {
				return ErrGoalChanged
			}
			g.Objective = text
			return nil
		}, e.putGoalDocument(ctx, receipt))
	})
}

// ClearOwnerGoal cancels the goal goalID. A run that is working goes on without it.
func (e *Engine) ClearOwnerGoal(ctx context.Context, id, goalID string, receipt map[string]json.RawMessage) error {
	err := e.ownerGoal(ctx, id, goalID, func(view *harness.View, g *harness.Goal) error {
		if g.Status == "cancelled" {
			return e.Store.PutStates(ctx, receipt)
		}
		return view.GoalChange(ctx, goalID, func(g *harness.Goal) error {
			now := time.Now().UTC()
			g.Status, g.CancelledAt = "cancelled", &now
			return nil
		}, e.putGoalDocument(ctx, receipt))
	})
	if err != nil {
		return err
	}
	return e.dropGoalResume(ctx, id)
}

func (e *Engine) putGoalDocument(ctx context.Context, more map[string]json.RawMessage) func(string, json.RawMessage) error {
	return func(key string, document json.RawMessage) error {
		states := map[string]json.RawMessage{key: document}
		maps.Copy(states, more)
		return e.Store.PutStates(ctx, states)
	}
}

// CloseOwnerGoal puts a reached goal away.
func (e *Engine) CloseOwnerGoal(ctx context.Context, id, goalID string, receipt map[string]json.RawMessage) error {
	return e.ownerGoal(ctx, id, goalID, func(_ *harness.View, g *harness.Goal) error {
		if g.Status != "completed" {
			return ErrGoalChanged
		}
		record, err := e.goalRecord(ctx, id, g)
		if err != nil {
			return err
		}
		states := map[string]json.RawMessage{}
		maps.Copy(states, receipt)
		if record != nil && !record.Closed {
			record.Closed = true
			raw, err := json.Marshal(record)
			if err != nil {
				return err
			}
			states[continualKey("goal-view", id)] = raw
		}
		return e.Store.PutStates(ctx, states)
	})
}

// goalSeenKey carries the goal that a model step has seen (*goalSeen): in its
// prompt, or since then by setting or reading it in the step's cell.
type goalSeenKey struct{}
type goalSeen struct{ goal *harness.Goal }

func (e *Engine) sawGoal(ctx context.Context, g *harness.Goal) {
	if seen, _ := ctx.Value(goalSeenKey{}).(*goalSeen); seen != nil {
		e.mu.Lock()
		seen.goal = g
		e.mu.Unlock()
	}
}

// getGoal is the agent's goals.get.
func (e *Engine) getGoal(ctx context.Context, id string) (*harness.Goal, error) {
	view, err := e.Harness.View(id, false)
	if err != nil {
		return nil, err
	}
	g, err := view.GoalGet(ctx)
	if err == nil {
		e.sawGoal(ctx, g)
	}
	return g, err
}

// completeGoal is the agent's goals.complete. A step that was shown another
// text of this goal cannot say that the goal is reached.
func (e *Engine) completeGoal(ctx context.Context, id string, achieved bool) (*harness.Goal, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	view, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return nil, err
	}
	if seen, _ := ctx.Value(goalSeenKey{}).(*goalSeen); seen != nil && seen.goal != nil && g != nil && seen.goal.ID == g.ID && seen.goal.Objective != g.Objective {
		return nil, errors.New("harness: the owner changed the text of the goal after this step began; you see it at your next step, so judge the new text there")
	}
	return view.GoalComplete(ctx, achieved)
}

// clearGoal is the agent's goals.clear.
func (e *Engine) clearGoal(ctx context.Context, id string, userRequested bool) (*harness.Goal, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	view, err := e.Harness.View(id, false)
	if err != nil {
		return nil, err
	}
	return view.GoalClear(ctx, userRequested)
}

// dropGoalResume takes back resume messages that no worker has claimed; a
// claimed one is not stored (storeInput).
func (e *Engine) dropGoalResume(ctx context.Context, id string) error {
	if e.Tasks == nil {
		return nil
	}
	open, err := e.Tasks.OpenInputs(ctx, id)
	if err != nil {
		return err
	}
	var ids []string
	for _, item := range open {
		if item.Status == "pending" && item.Source.Event == eventGoalResume {
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err = e.Tasks.CancelPending(ctx, id, ids)
	return err
}
