package localapi

import "time"

// Commands on the goal of a conversation (capability "goal"). A goal is set
// with input.submit: InputPayload.Goal. Except for goal.edit, a command whose
// effect is there already is accepted and changes nothing.
const (
	CommandGoalEdit = "goal.edit" // GoalEditPayload
	// CommandGoalPause stops the agent from going on by itself; a running turn is finished.
	CommandGoalPause = "goal.pause" // GoalPayload
	// CommandGoalResume lets the agent go on, with a turn of its own unless one is running.
	CommandGoalResume = "goal.resume" // GoalPayload
	// CommandGoalClear takes the goal away without a claim that it was reached; a running turn goes on.
	CommandGoalClear = "goal.clear" // GoalPayload
	// CommandGoalClose puts a reached goal away, for every client.
	CommandGoalClose = "goal.close" // GoalPayload
)

// Values of details.reason when a goal command or a goal input is refused (409).
const (
	// ReasonGoalActive: the conversation has an unfinished goal, named by
	// details.goal_id. Ask the owner; InputGoal.Replaces takes its place.
	ReasonGoalActive = "goal_active"
	// ReasonGoalQueued: a message that sets another goal still waits in the queue.
	ReasonGoalQueued = "goal_queued"
	// ReasonGoalChanged: the goal, or the text that was edited, is no longer the current one. Read it again.
	ReasonGoalChanged = "goal_changed"
	// ReasonGoalBudget: the token budget is used up or its use is unknown, so the goal cannot go on.
	ReasonGoalBudget = "goal_budget"
)

// MaxGoalChars bounds the text of a goal.
const MaxGoalChars = 8000

// InputGoal makes the text of an input the goal of the conversation: the agent
// keeps working until it marks the goal as reached. The goal exists from the
// moment the message is in the history; a message that never gets there sets
// none. Attachments belong to the message, not to the goal.
type InputGoal struct {
	// Replaces is the ID of the unfinished goal that the owner agreed to replace.
	Replaces string `json:"replaces,omitempty"`
}

// GoalPayload names the goal a command is for (Goal.ID).
type GoalPayload struct {
	GoalID string `json:"goal_id"`
}

// GoalEditPayload is goal.edit. Revision is Goal.Revision of the text the edit
// was made from. Counters, budget and a pause stay; no turn is started.
type GoalEditPayload struct {
	GoalID   string `json:"goal_id"`
	Revision string `json:"revision"`
	Text     string `json:"text"`
}

// Goal states and, for a paused or idle goal, reasons.
const (
	GoalActive = "active" // the agent works on it, or waits for work that wakes it
	GoalPaused = "paused"
	// GoalIdle: not paused, but nothing works on it: the next message or goal.resume lets it go on.
	GoalIdle    = "idle"
	GoalReached = "reached" // until goal.close or the next goal

	GoalReasonOwner       = "owner"       // paused: by the owner
	GoalReasonStopped     = "stopped"     // paused: the owner stopped the conversation
	GoalReasonStepLimit   = "step_limit"  // paused: the turn reached its limit of model steps
	GoalReasonBudget      = "budget"      // paused: the token budget is used up or its use unknown; goal.resume is refused
	GoalReasonWaiting     = "waiting"     // idle: the agent ended its turn
	GoalReasonScheduled   = "scheduled"   // idle: the agent ended its turn; a schedule, heartbeat or watch will wake it
	GoalReasonFailed      = "failed"      // idle: the last turn failed
	GoalReasonInterrupted = "interrupted" // idle: the last turn was cut off, for example by a restart
)

// Goal is the goal of a conversation (Conversation.Goal), set by the owner's
// command or by the agent on the owner's words. Absent without one, after
// goal.clear and after goal.close.
type Goal struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Revision string `json:"revision"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	// SetBy is "owner" or "agent"; absent when unknown.
	SetBy     string     `json:"set_by,omitempty"`
	SetAt     time.Time  `json:"set_at"`
	ReachedAt *time.Time `json:"reached_at,omitempty"`
	// ElapsedMS is the time from setting to reaching the goal, or until AsOf,
	// without its pauses; it runs on while State is active or idle. Turns are
	// the turns of the conversation that worked on it. Both are absent for a
	// goal set by an earlier release.
	ElapsedMS *int64    `json:"elapsed_ms,omitempty"`
	AsOf      time.Time `json:"as_of"`
	Turns     *int64    `json:"turns,omitempty"`
	// Tokens are those the model reported; TokensPartial: some were not reported.
	Tokens        int64 `json:"tokens"`
	TokensPartial bool  `json:"tokens_partial,omitempty"`
	TokenBudget   int64 `json:"token_budget,omitempty"` // absent: no limit
}
