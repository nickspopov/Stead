package localclient

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
)

// SubmitGoal is Submit with text as the goal of the conversation. replaces is
// the unfinished goal the owner agreed to replace, else "".
func (c *Client) SubmitGoal(ctx context.Context, requestID, conv, text, mode string, epoch int64, replaces string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandInputSubmit, conv, localapi.InputPayload{Text: text, Mode: mode, ResidentEpoch: epoch, Goal: &localapi.InputGoal{Replaces: replaces}})
}

// GoalCommand is goal.pause, goal.resume, goal.clear or goal.close for the goal.
func (c *Client) GoalCommand(ctx context.Context, requestID, kind, conv, goal string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, kind, conv, localapi.GoalPayload{GoalID: goal})
}

// GoalEdit changes the text of a goal; revision is that of the text it was made from.
func (c *Client) GoalEdit(ctx context.Context, requestID, conv, goal, revision, text string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandGoalEdit, conv, localapi.GoalEditPayload{GoalID: goal, Revision: revision, Text: text})
}

// GoalWord is an action on the goal there is: "/goal pause".
type GoalWord string

const (
	GoalShow   GoalWord = "" // "/goal" alone
	GoalPause  GoalWord = "pause"
	GoalResume GoalWord = "resume"
	GoalClear  GoalWord = "clear"
)

// Command is the command type of a word other than GoalShow.
func (w GoalWord) Command() string { return "goal." + string(w) }

// ParseGoal reads the "/goal" of a text client: a goal to set, which can have
// many lines, or a word that acts on the goal there is. ok is false for any
// other text. Such a text must not be sent as a message, where it would look
// like a goal and be none.
func ParseGoal(text string) (goal string, word GoalWord, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "/goal")
	if after, _ := utf8.DecodeRuneInString(rest); !ok || rest != "" && !unicode.IsSpace(after) {
		return "", "", false
	}
	switch rest = strings.TrimSpace(rest); GoalWord(rest) {
	case GoalShow, GoalPause, GoalResume, GoalClear:
		return "", GoalWord(rest), true
	default:
		return rest, "", true
	}
}

var goalReasons = map[string]string{
	localapi.GoalReasonOwner:       "paused by you",
	localapi.GoalReasonStopped:     "paused: you stopped the agent",
	localapi.GoalReasonStepLimit:   "paused: step limit of one turn",
	localapi.GoalReasonBudget:      "paused: token budget used up or its use unknown",
	localapi.GoalReasonWaiting:     "not reached; the agent waits for you",
	localapi.GoalReasonScheduled:   "not reached; the agent waits for its next schedule or watch",
	localapi.GoalReasonFailed:      "not reached; the last turn failed",
	localapi.GoalReasonInterrupted: "not reached; the last turn was interrupted",
}

// DescribeGoal is the goal in words: its state, time, turns, tokens and text.
func DescribeGoal(g *localapi.Goal) string {
	if g == nil {
		return "No goal here. Set one with /goal and what must be true."
	}
	state := "working on it"
	if g.State == localapi.GoalReached {
		state = "reached"
	} else if g.Reason != "" {
		state = goalReasons[g.Reason]
	}
	parts := []string{state}
	if g.ElapsedMS != nil {
		parts = append(parts, (time.Duration(*g.ElapsedMS) * time.Millisecond).Truncate(time.Minute).String())
		parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], "0s")
		if parts[len(parts)-1] == "" {
			parts[len(parts)-1] = "<1m"
		}
	}
	if g.Turns != nil {
		parts = append(parts, fmt.Sprintf("%d turns", *g.Turns))
	}
	tokens := fmt.Sprintf("%d tokens", g.Tokens)
	if g.TokenBudget > 0 {
		tokens = fmt.Sprintf("%d of %d tokens", g.Tokens, g.TokenBudget)
	}
	if g.TokensPartial {
		tokens = "at least " + tokens
	}
	return "Goal (" + strings.Join(append(parts, tokens), " · ") + "): " + g.Text
}
