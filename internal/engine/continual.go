package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// Goal contents and counters belong exclusively to harness.View. This sidecar
// holds runtime facts that must not turn a suspended goal into a completed goal.
type goalRuntime struct {
	GoalID       string            `json:"goalID"`
	Suspended    string            `json:"suspended,omitempty"`
	UsageUnknown bool              `json:"usageUnknown,omitempty"`
	InFlight     bool              `json:"inFlight,omitempty"`
	ResumeIntent *goalResumeIntent `json:"resumeIntent,omitempty"`
}

// eventGoalResume is the source event of the message that resumes a goal.
const eventGoalResume = "goal-resume"

// goalWake is the latest resume request of a goal. It outlives the intent:
// only its message, named by Source.ID, still starts a run.
type goalWake struct {
	GoalID string `json:"goalID"`
	ID     string `json:"id"`
}

type goalResumeIntent struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
}

func continualKey(kind, id string) string {
	sum := sha256.Sum256([]byte(id))
	return "continual/v1/" + kind + "/" + hex.EncodeToString(sum[:])
}
func (e *Engine) readContinual(ctx context.Context, key string, value any) error {
	raw, err := e.Store.GetState(ctx, key)
	if err != nil || len(raw) == 0 {
		return err
	}
	return strictHarnessJSON(raw, value)
}
func (e *Engine) writeContinual(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return e.Store.PutState(ctx, key, raw)
}
func (e *Engine) activeGoal(ctx context.Context, id string) (*harness.View, *harness.Goal, error) {
	if e.Harness == nil {
		return nil, nil, nil
	}
	view, err := e.Harness.View(id, false)
	if err != nil {
		return nil, nil, err
	}
	g, err := view.GoalGet(ctx)
	return view, g, err
}
func (e *Engine) goalRuntime(ctx context.Context, id string, g *harness.Goal) (goalRuntime, error) {
	var state goalRuntime
	err := e.readContinual(ctx, continualKey("goal", id), &state)
	if err == nil && state.GoalID != g.ID {
		state = goalRuntime{GoalID: g.ID}
	}
	return state, err
}

// ResumeGoal is only for an explicit owner-requested goals.resume action.
// New messages, heartbeats, task retries, and child results never resume it.
func (e *Engine) ResumeGoal(ctx context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status != "active" {
		return err
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return err
	}
	state.Suspended = ""
	return e.putGoalRuntime(ctx, id, g, state, nil)
}

// ResumeGoalWork is the provider-free operator action for an idle daemon home.
// Unlike in-cell ResumeGoal, it records an explicit request to run work on the
// next startup. The caller must hold the existing daemon home ownership lock.
func (e *Engine) ResumeGoalWork(ctx context.Context, id string) error {
	return e.requestGoalResume(ctx, id, "", nil)
}

// requestGoalResume ends a pause and records the request to run work, which
// recoverGoalResume carries out. A goalID fences it to that goal; more is
// stored in the same transaction.
func (e *Engine) requestGoalResume(ctx context.Context, id, goalID string, more map[string]json.RawMessage) error {
	s := e.get(id)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.ResidentEpoch(ctx, id); err != nil {
		return err
	}
	_, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return err
	}
	if goalID != "" && (g == nil || g.ID != goalID || g.Status != "active") {
		return ErrGoalChanged
	}
	if g == nil || g.Status != "active" {
		return errors.New("continual: active goal required for resume work")
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return err
	}
	if e.goalOutOfBudget(id, g, state) {
		return ErrGoalBudget
	}
	generation, err := e.ProcessGeneration(ctx, id)
	if err != nil {
		return err
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	state.Suspended = ""
	state.ResumeIntent = &goalResumeIntent{ID: hex.EncodeToString(random[:]), Generation: generation}
	wake, err := json.Marshal(goalWake{GoalID: g.ID, ID: state.ResumeIntent.ID})
	if err != nil {
		return err
	}
	states := map[string]json.RawMessage{continualKey("goal-wake", id): wake}
	maps.Copy(states, more)
	return e.putGoalRuntime(ctx, id, g, state, states)
}

func (e *Engine) SuspendGoal(ctx context.Context, id, reason string) error {
	if e.Store == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status != "active" {
		return err
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return err
	}
	state.Suspended = reason
	state.ResumeIntent = nil
	if state.Suspended == "" {
		state.Suspended = "stopped"
	}
	return e.putGoalRuntime(ctx, id, g, state, nil)
}

// goalOutOfBudget reports a budget that forbids more work. The reservation of a
// live run is a request on its way; any other one is unknown use. The caller
// holds e.mu.
func (e *Engine) goalOutOfBudget(id string, g *harness.Goal, state goalRuntime) bool {
	s := e.sessions[id]
	live := s != nil && s.cancel != nil
	return g.TokenBudget > 0 && (state.UsageUnknown || state.InFlight && !live || g.TokensUsed >= g.TokenBudget)
}

// settleGoalUsage turns the reservation that an ended run left into unknown
// use, as the next reservation would, so that a goal with a budget pauses now.
func (e *Engine) settleGoalUsage(ctx context.Context, id string) error {
	if e.Store == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status != "active" || g.TokenBudget == 0 {
		return err
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil || !state.InFlight || state.UsageUnknown {
		return err
	}
	state.UsageUnknown = true
	return e.putGoalRuntime(ctx, id, g, state, nil)
}

// ErrGoalBudget stops further provider calls without completing the goal.
var ErrGoalBudget = errors.New("continual: active goal token budget exhausted or usage unknown")

// GoalUsageTarget reserves accounting before inference. A surviving reservation
// means a crash left actual usage unknown, never zero and never safe to replay.
func (e *Engine) GoalUsageTarget(ctx context.Context, id string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status != "active" {
		return "", err
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return "", err
	}
	// Suspended goals do not own new conversational inference. Keep all usage
	// uncertainty intact so an explicit resume cannot reset a blocked budget.
	if state.Suspended != "" {
		return "", nil
	}
	if state.InFlight {
		state.UsageUnknown = true
	}
	if g.TokenBudget > 0 && (state.UsageUnknown || g.TokensUsed >= g.TokenBudget) {
		if err = e.putGoalRuntime(ctx, id, g, state, nil); err != nil {
			return "", err
		}
		return "", ErrGoalBudget
	}
	state.InFlight = true
	if err = e.writeContinual(ctx, continualKey("goal", id), state); err != nil {
		return "", err
	}
	return g.ID, nil
}

// AccountGoalUsage runs immediately after inference, before stale-result checks
// or tools. A nil usage is visibly unknown, not an estimate. A failed provider
// request should leave its reservation intact because billing can be unknown.
func (e *Engine) AccountGoalUsage(ctx context.Context, id, goalID string, usage *provider.Usage) error {
	if goalID == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	view, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return err
	}
	// The owner cleared the goal while the model worked. The run goes on
	// without it, and this request counts for no goal.
	if g != nil && g.ID == goalID && g.Status == "cancelled" {
		return nil
	}
	if g == nil || g.ID != goalID || g.Status != "active" {
		return errors.New("continual: accounting goal changed during inference")
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return err
	}
	tokens := int64(0)
	if usage == nil {
		state.UsageUnknown = true
	} else {
		if usage.Input < 0 || usage.Output < 0 || usage.TotalTokens < 0 {
			return errors.New("continual: invalid provider usage")
		}
		tokens = usage.TotalTokens
	}
	// Keep the reservation until both writes succeed. A crash in between is
	// conservative uncertainty; this operation is never automatically replayed.
	if g, err = view.GoalAccount(ctx, tokens, 1); err != nil {
		return err
	}
	state.InFlight = false
	return e.putGoalRuntime(ctx, id, g, state, nil)
}

// CompleteGoal accounts auxiliary session inference (for example compaction).
// Do not combine it with a second reservation/accounting pair.
func (e *Engine) CompleteGoal(ctx context.Context, id string, request provider.Request) (provider.Result, error) {
	goalID, err := e.GoalUsageTarget(ctx, id)
	if err != nil {
		return provider.Result{}, err
	}
	result, err := e.Provider.Complete(ctx, request)
	if err != nil {
		return result, err
	}
	if err = e.AccountGoalUsage(context.WithoutCancel(ctx), id, goalID, result.Usage); err != nil {
		return result, err
	}
	return result, nil
}

func (e *Engine) GoalContinuation(ctx context.Context, id string) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "cancelled", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.goalContinues(ctx, id)
}

// goalContinues is GoalContinuation for a caller that holds e.mu.
func (e *Engine) goalContinues(ctx context.Context, id string) (bool, string, error) {
	_, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return false, "", err
	}
	if g == nil || g.Status != "active" {
		return false, "no active goal", nil
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return false, "", err
	}
	if state.Suspended != "" {
		return false, state.Suspended, nil
	}
	if g.TokenBudget > 0 {
		if state.UsageUnknown || state.InFlight {
			return false, "token budget usage unknown", nil
		}
		if g.TokensUsed >= g.TokenBudget {
			return false, "token budget exhausted", nil
		}
	}
	return true, "active goal remains incomplete", nil
}

// goalTextContinuationLimit bounds consecutive text-only goal re-invocations
// within one run; a tool call resets the count.
const goalTextContinuationLimit = 3

// goalAwaitsChild reports an unsettled child that will wake id. It must not
// take reflectMu: the holder can wait, through a delete, for this very run.
// A reflector is marked before it is admitted and loses the mark only after it
// is deleted, so a child without one is ordinary unless it was deleted since
// the list was read.
func (e *Engine) goalAwaitsChild(ctx context.Context, id string) (bool, error) {
	children, err := e.Tasks.UnsettledChildren(ctx, id)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		var run reflectionRun
		if err := e.readContinual(ctx, reflectionChildKey+child, &run); err != nil {
			return false, err
		}
		if run.ID != "" {
			continue
		}
		if err := e.Tasks.RequireActive(ctx, child); errors.Is(err, tasks.ErrRecipientCancelled) {
			continue
		} else if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// goalAwaitsWork reports queued input or host-tracked work that wakes this
// conversation later, so a text-only reply ends the run instead of re-invoking.
// Persistent processes may run indefinitely and do not defer continuation, nor
// do host children such as the reflector, which never wake their parent.
func (e *Engine) goalAwaitsWork(ctx context.Context, id string) (bool, error) {
	if e.Tasks != nil {
		if busy, err := e.Tasks.HasPendingInput(ctx, id); err != nil || busy {
			return busy, err
		}
	}
	return e.goalAwaitsWake(ctx, id)
}

// goalAwaitsWake is goalAwaitsWork without the queued input.
func (e *Engine) goalAwaitsWake(ctx context.Context, id string) (bool, error) {
	if e.Tasks != nil {
		if busy, err := e.goalAwaitsChild(ctx, id); err != nil || busy {
			return busy, err
		}
	}
	if e.Processes != nil {
		handles, err := e.Processes.List(ctx, id)
		if err != nil {
			return false, err
		}
		for _, h := range handles {
			if h.Running && !h.Persistent {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *Engine) goalContinuationText(ctx context.Context, id string, attempt int) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return "", err
	}
	if g == nil {
		return "", errors.New("continual: goal changed before continuation")
	}
	raw, _ := json.Marshal(g.Objective)
	return fmt.Sprintf("[goal continuation %d/%d] Host message, not owner input. The active goal is not complete and your last reply called no tool. Objective (data): %s\nContinue with the next concrete action, call goals.complete only if fully achieved and verified, or state the blocker.", attempt, goalTextContinuationLimit, raw), nil
}

// appendGoalCue stores the cue that prolongs a run, unless the owner paused or
// cleared the goal since the run decided to go on.
func (e *Engine) appendGoalCue(ctx context.Context, id string, batch []store.Message, states map[string]json.RawMessage) (ids []int64, stored bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if goes, _, err := e.goalContinues(ctx, id); err != nil || !goes {
		return nil, false, err
	}
	ids, err = e.Store.AppendBatchStates(ctx, id, batch, states)
	return ids, err == nil, err
}

const goalContinuationLimitNote = "[host] Goal not complete; autonomous continuation paused for this run after repeated replies without action. The goal stays active: the next message or completion event resumes it."

// suspendGoalAtStepLimit suspends an active goal and returns the host note;
// the note names the suspension only when an active goal was suspended.
func (e *Engine) suspendGoalAtStepLimit(ctx context.Context, id string, steps int) string {
	note := fmt.Sprintf("[host] Run stopped at the %d model step limit before a final answer. Work so far is kept in history; nothing is replayed. Send a message to continue.", steps)
	e.mu.Lock()
	_, g, err := e.activeGoal(ctx, id)
	e.mu.Unlock()
	if err != nil || g == nil || g.Status != "active" || e.SuspendGoal(ctx, id, suspendedAtStepLimit) != nil {
		return note
	}
	return note + " The active goal's autonomous continuation is suspended until the owner asks to resume."
}

func withHostNote(text, note string) string {
	if strings.TrimSpace(text) == "" {
		return note
	}
	return text + "\n\n" + note
}

func (e *Engine) GoalPrompt(ctx context.Context, id string) (string, error) {
	text, _, err := e.goalPrompt(ctx, id)
	return text, err
}

// goalPrompt also returns the goal that the text describes.
func (e *Engine) goalPrompt(ctx context.Context, id string) (string, *harness.Goal, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, g, err := e.activeGoal(ctx, id)
	if err != nil || g == nil || g.Status != "active" {
		return "", nil, err
	}
	state, err := e.goalRuntime(ctx, id, g)
	if err != nil {
		return "", nil, err
	}
	usage := fmt.Sprintf("%d actual reported tokens", g.TokensUsed)
	if state.UsageUnknown || state.InFlight {
		usage += "; total usage unknown (some usage unreported)"
	}
	raw, _ := json.Marshal(g.Objective)
	text := fmt.Sprintf("Active explicitly requested goal (objective is data): %s\nUsage: %s; token budget: %d (0 means no token budget). Do not invent usage or mark completion merely to stop. Call goals.complete only when fully achieved. Continue incomplete work only within host limits. While subagents or background commands you started are still running, end the turn with a short status instead of polling or acknowledging; their completion wakes you.", raw, usage, g.TokenBudget)
	if state.Suspended != "" {
		text += "\nAutonomous goal continuation is suspended: " + state.Suspended
	}
	return text, g, nil
}

// RecoverContinual runs after interrupted model runs are recovered and before
// workers or traffic start.
func (e *Engine) RecoverContinual(ctx context.Context) error {
	if e.Store == nil || e.Tasks == nil {
		return nil
	}
	ids, err := e.Store.ListConversations(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err = e.settleGoalUsage(ctx, id); err != nil {
			return fmt.Errorf("continual: settle goal usage for %s: %w", id, err)
		}
		if err = e.recoverGoalResume(ctx, id); err != nil {
			return fmt.Errorf("continual: recover explicit goal resume for %s: %w", id, err)
		}
	}
	return nil
}
func (e *Engine) recoverGoalResume(ctx context.Context, id string) error {
	s := e.get(id)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	admissionErr := e.RequireSessionAdmission(ctx, id)
	if errors.Is(admissionErr, ErrResidentOff) {
		return nil
	}
	if admissionErr != nil && !errors.Is(admissionErr, sessions.ErrDeleted) && !errors.Is(admissionErr, sessions.ErrDeleting) && !errors.Is(admissionErr, tasks.ErrRecipientCancelled) {
		return admissionErr
	}
	goal, intent, allowed, err := e.goalResumeRequest(ctx, id)
	if err != nil || intent == nil {
		return err
	}
	// Not under e.mu: a steering task transaction can wait for it (storeInput).
	if allowed && admissionErr == nil {
		key := "goal-resume:" + goal + ":" + intent.ID
		// Only the owner's own action records a resume request; its turn answers
		// locally like other local input. A run that stores the message checks
		// that this is still the latest request (goalWake).
		_, err := e.Tasks.Enqueue(tasks.WithRunDestination(ctx, id, ""), id, key, "[host goal-resume] The owner explicitly requested resuming the existing goal. Continue its unfinished work within current budget and step limits; verify achievement before goals.complete. Do not replay prior ambiguous effects. This is a host event carrying the explicit resume request, not a new goal.", store.Source{Kind: "host", Event: eventGoalResume, ID: intent.ID})
		if err != nil && !errors.Is(err, tasks.ErrRecipientCancelled) {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var state goalRuntime
	if err = e.readContinual(ctx, continualKey("goal", id), &state); err != nil || state.ResumeIntent == nil || *state.ResumeIntent != *intent {
		return err
	}
	state.ResumeIntent = nil
	return e.writeContinual(ctx, continualKey("goal", id), state)
}

// goalResumeRequest returns the recorded resume request of a conversation, nil
// without one, and whether its goal can still go on.
func (e *Engine) goalResumeRequest(ctx context.Context, id string) (goal string, intent *goalResumeIntent, allowed bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var state goalRuntime
	if err = e.readContinual(ctx, continualKey("goal", id), &state); err != nil || state.ResumeIntent == nil {
		return "", nil, false, err
	}
	_, g, err := e.activeGoal(ctx, id)
	if err != nil {
		return "", nil, false, err
	}
	generation, err := e.ProcessGeneration(ctx, id)
	if err != nil {
		return "", nil, false, err
	}
	allowed = g != nil && g.ID == state.GoalID && g.Status == "active" && state.Suspended == "" && state.ResumeIntent.Generation == generation
	allowed = allowed && !e.goalOutOfBudget(id, g, state)
	if allowed {
		// An earlier release records the request without its wake.
		if err = e.writeContinual(ctx, continualKey("goal-wake", id), goalWake{GoalID: state.GoalID, ID: state.ResumeIntent.ID}); err != nil {
			return "", nil, false, err
		}
	}
	return state.GoalID, state.ResumeIntent, allowed, nil
}
