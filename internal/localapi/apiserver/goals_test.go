package apiserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/provider"
)

func apiReason(err error) string {
	var e *localclient.Error
	if errors.As(err, &e) {
		return e.Details["reason"]
	}
	return ""
}

// askingProvider only asks back.
type askingProvider struct{}

func (askingProvider) Complete(context.Context, provider.Request) (provider.Result, error) {
	return provider.Result{Text: "Which way?", Usage: &provider.Usage{TotalTokens: 1}}, nil
}

// All an interface does with goals goes through the local API.
func TestGoalOverTheAPI(t *testing.T) {
	d := startDaemonWithProvider(t, askingProvider{})
	ctx := context.Background()
	if err := d.host.Engine.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	conv := createLocal(t, d, "goal-1", "")
	read := func() *localapi.Goal {
		t.Helper()
		snapshot, err := d.client.Snapshot(ctx, conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Conversation.Goal
	}
	// goal also compares the list, so nothing may set or clear a goal meanwhile.
	goal := func() *localapi.Goal {
		t.Helper()
		g := read()
		list, err := d.client.Conversations(ctx, "", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list.Conversations {
			if c.ID == conv && (c.Goal == nil) != (g == nil) {
				t.Fatalf("list %+v snapshot %+v", c.Goal, g)
			}
		}
		return g
	}
	if goal() != nil {
		t.Fatal("a goal from nowhere")
	}
	if _, err := d.client.SubmitGoal(ctx, "set-1", conv, "first line\nsecond line", localapi.ModeFollowUp, 0, ""); err != nil {
		t.Fatal(err)
	}
	var g *localapi.Goal
	for deadline := time.Now().Add(10 * time.Second); g == nil || g.State != localapi.GoalIdle; g = read() {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", g)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if g = goal(); g.Text != "first line\nsecond line" || g.SetBy != "owner" || g.Turns == nil || *g.Turns != 1 || g.ElapsedMS == nil || g.AsOf.IsZero() || g.Revision == "" {
		t.Fatalf("%+v", g)
	}
	snapshot, err := d.client.Snapshot(ctx, conv, 10)
	if err != nil || snapshot.Rows[0].Source == nil || !snapshot.Rows[0].Source.Goal {
		t.Fatalf("the message is not marked: %+v %v", snapshot.Rows, err)
	}
	if _, err = d.client.SubmitGoal(ctx, "set-2", conv, "another", localapi.ModeFollowUp, 0, ""); apiCode(err) != localapi.CodeConflict || apiReason(err) != localapi.ReasonGoalActive {
		t.Fatal(err)
	}
	if _, err = d.client.GoalEdit(ctx, "edit-1", conv, g.ID, "stale", "edited"); apiReason(err) != localapi.ReasonGoalChanged {
		t.Fatal(err)
	}
	if _, err = d.client.GoalEdit(ctx, "edit-2", conv, g.ID, g.Revision, "edited"); err != nil {
		t.Fatal(err)
	}
	if _, err = d.client.GoalCommand(ctx, "pause-1", localapi.CommandGoalPause, conv, g.ID); err != nil {
		t.Fatal(err)
	}
	if g = goal(); g.Text != "edited" || g.State != localapi.GoalPaused || g.Reason != localapi.GoalReasonOwner {
		t.Fatalf("%+v", g)
	}
	if _, err = d.client.GoalCommand(ctx, "close-1", localapi.CommandGoalClose, conv, g.ID); apiReason(err) != localapi.ReasonGoalChanged {
		t.Fatal("only a reached goal can be closed:", err)
	}
	if _, err = d.client.GoalCommand(ctx, "clear-0", localapi.CommandGoalClear, conv, ""); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatal(err)
	}
	if _, err = d.client.GoalCommand(ctx, "clear-1", localapi.CommandGoalClear, conv, g.ID); err != nil {
		t.Fatal(err)
	}
	if g = goal(); g != nil {
		t.Fatalf("%+v", g)
	}
	if _, err = d.client.SubmitGoal(ctx, "long", conv, strings.Repeat("g", localapi.MaxGoalChars+1), localapi.ModeFollowUp, 0, ""); apiCode(err) != localapi.CodeInvalidRequest || !strings.Contains(err.Error(), "8001") || localapi.MaxGoalChars != harness.MaxEntryChars {
		t.Fatal(err)
	}
}

// A record from a newer release must not make unrelated conversations disappear.
// Reads never repair it, and an action that needs it is refused. Clear needs
// only the goal itself, so it is the way out when that can be read.
func TestConversationListIsolatesUnreadableGoals(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, raw string
		clears            bool
	}{
		{"future record", "continual/v1/goal-view/", `{"goalID":"%s","futureField":true}`, true},
		{"future runtime", "continual/v1/goal/", `{"goalID":"%s","futureField":true}`, true},
		{"future harness", "harness/v1/session/", `{"schema":2,"entries":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := startDaemonWithProvider(t, askingProvider{})
			ctx := context.Background()
			e := d.host.Engine
			if err := e.ConfigureHarness(); err != nil {
				t.Fatal(err)
			}
			bad := createLocal(t, d, "unreadable", "")
			healthy := createLocal(t, d, "healthy", "")
			empty := createLocal(t, d, "empty", "")
			goals := map[string]*harness.Goal{}
			for _, id := range []string{bad, healthy} {
				v, err := e.Harness.View(id, false)
				if err != nil {
					t.Fatal(err)
				}
				g, err := v.GoalCreate(ctx, "Synthetic test goal", 0, true)
				if err != nil {
					t.Fatal(err)
				}
				goals[id] = g
			}
			sum := sha256.Sum256([]byte(bad))
			key := fmt.Sprintf("%s%x", tc.prefix, sum)
			raw := json.RawMessage(strings.ReplaceAll(tc.raw, "%s", goals[bad].ID))
			if err := e.Store.PutState(ctx, key, raw); err != nil {
				t.Fatal(err)
			}
			for _, limit := range []int{1, 50} {
				// Page through all rows, including the unreadable one.
				rows := map[string]localapi.Conversation{}
				cursor := ""
				for {
					list, err := d.client.Conversations(ctx, "", limit, cursor)
					if err != nil {
						t.Fatal(err)
					}
					for _, c := range list.Conversations {
						if _, exists := rows[c.ID]; exists {
							t.Fatal("duplicate row", c.ID)
						}
						rows[c.ID] = c
					}
					cursor = list.NextCursor
					if cursor == "" {
						break
					}
				}
				if len(rows) != 3 {
					t.Fatalf("rows: %+v", rows)
				}
				if c := rows[bad]; !c.GoalUnavailable || c.Goal != nil {
					t.Fatalf("unreadable: %+v", c)
				}
				if c := rows[healthy]; c.GoalUnavailable || c.Goal == nil || c.Goal.ID != goals[healthy].ID {
					t.Fatalf("healthy: %+v", c)
				}
				if c := rows[empty]; c.GoalUnavailable || c.Goal != nil {
					t.Fatalf("empty: %+v", c)
				}
			}
			if _, err := d.client.Snapshot(ctx, bad, 10); err == nil {
				t.Fatal("unreadable snapshot succeeded")
			}
			if _, err := d.client.Snapshot(ctx, healthy, 10); err != nil {
				t.Fatal(err)
			}
			if _, err := d.client.GoalCommand(ctx, "pause-bad", localapi.CommandGoalPause, bad, goals[bad].ID); err == nil {
				t.Fatal("unreadable goal mutated")
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			srv := &server{Config: Config{Host: d.host}}
			if err := srv.withListedGoals(cancelled, &localapi.Conversation{ID: bad}); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation swallowed: %v", err)
			}
			if got, err := e.Store.GetState(ctx, key); err != nil || string(got) != string(raw) {
				t.Fatalf("record changed: %s, %v", got, err)
			}
			_, err := d.client.GoalCommand(ctx, "clear-bad", localapi.CommandGoalClear, bad, goals[bad].ID)
			if (err == nil) != tc.clears {
				t.Fatalf("clear: %v", err)
			}
			if tc.clears {
				if snapshot, err := d.client.Snapshot(ctx, bad, 10); err != nil || snapshot.Conversation.Goal != nil {
					t.Fatalf("after clear: %+v, %v", snapshot.Conversation.Goal, err)
				}
			}
		})
	}
}

// The list is read often: a lasting error is logged once, and again only when
// it changes or comes back.
func TestGoalReadErrorIsLoggedOnce(t *testing.T) {
	s := &server{}
	broken, other := errors.New("broken"), errors.New("other")
	for i, step := range []struct {
		id   string
		err  error
		want bool
	}{{"a", broken, true}, {"a", broken, false}, {"b", broken, true}, {"a", other, true}, {"a", nil, false}, {"a", other, true}, {"a", other, false}} {
		if got := s.newGoalError(step.id, step.err); got != step.want {
			t.Fatalf("step %d: %v", i, got)
		}
	}
}
