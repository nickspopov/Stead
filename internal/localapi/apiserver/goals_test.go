package apiserver

import (
	"context"
	"errors"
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
	goal := func() *localapi.Goal {
		t.Helper()
		snapshot, err := d.client.Snapshot(ctx, conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		list, err := d.client.Conversations(ctx, "", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list.Conversations {
			if c.ID == conv && (c.Goal == nil) != (snapshot.Conversation.Goal == nil) {
				t.Fatalf("list %+v snapshot %+v", c.Goal, snapshot.Conversation.Goal)
			}
		}
		return snapshot.Conversation.Goal
	}
	if goal() != nil {
		t.Fatal("a goal from nowhere")
	}
	if _, err := d.client.SubmitGoal(ctx, "set-1", conv, "first line\nsecond line", localapi.ModeFollowUp, 0, ""); err != nil {
		t.Fatal(err)
	}
	var g *localapi.Goal
	for deadline := time.Now().Add(10 * time.Second); g == nil || g.State != localapi.GoalIdle; g = goal() {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", g)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if g.Text != "first line\nsecond line" || g.SetBy != "owner" || g.Turns == nil || *g.Turns != 1 || g.ElapsedMS == nil || g.AsOf.IsZero() || g.Revision == "" {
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
