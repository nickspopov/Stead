package localclient

import (
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestParseGoal(t *testing.T) {
	for text, want := range map[string]struct {
		goal string
		word GoalWord
		ok   bool
	}{
		"/goal ship it":                    {goal: "ship it", ok: true},
		"\n /goal first line\nsecond\n":    {goal: "first line\nsecond", ok: true},
		"/goal\nall tests pass":            {goal: "all tests pass", ok: true},
		"/goal":                            {ok: true},
		"/goal pause ":                     {word: GoalPause, ok: true},
		"/goal resume":                     {word: GoalResume, ok: true},
		"/goal clear":                      {word: GoalClear, ok: true},
		"/goal pause the nightly job":      {goal: "pause the nightly job", ok: true},
		"/goal\u00a0pasted":                {goal: "pasted", ok: true},
		"/goals are good":                  {},
		"What does /goal do?":              {},
		"an ordinary message\n/goal later": {},
	} {
		goal, word, ok := ParseGoal(text)
		if goal != want.goal || word != want.word || ok != want.ok {
			t.Errorf("%q: %q %q %v", text, goal, word, ok)
		}
	}
}

func TestDescribeGoal(t *testing.T) {
	elapsed, turns := (72 * time.Minute).Milliseconds(), int64(18)
	for want, g := range map[string]*localapi.Goal{
		"No goal here. Set one with /goal and what must be true.":                 nil,
		"Goal (working on it · 1h12m · 18 turns · 7 tokens): ship it":             {Text: "ship it", State: localapi.GoalActive, ElapsedMS: &elapsed, Turns: &turns, Tokens: 7},
		"Goal (paused: step limit of one turn · at least 7 of 9 tokens): ship it": {Text: "ship it", State: localapi.GoalPaused, Reason: localapi.GoalReasonStepLimit, Tokens: 7, TokenBudget: 9, TokensPartial: true},
		"Goal (reached · 7 tokens): ship it":                                      {Text: "ship it", State: localapi.GoalReached, Tokens: 7},
	} {
		if got := DescribeGoal(g); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
