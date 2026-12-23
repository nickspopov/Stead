package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// The agent sets a goal on the owner's word with its record, but not while a
// goal of the owner waits in the queue; clients hear of every change.
func TestAgentGoalYieldsToTheOwnersQueuedGoal(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	hub := NewHub()
	e.Observer = hub
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	create := func() error {
		_, err := e.harnessCapability(ctx, id, "goals.create", json.RawMessage(`{"objective":"on the owner's word","user_requested":true}`))
		return err
	}
	work, err := queue.EnqueueWithMode(ctx, id, "local:g1", "the owner's goal", "steer", store.Source{Kind: "owner", Via: "local", Goal: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = create(); err == nil || !strings.Contains(err.Error(), "owner has just set a goal") {
		t.Fatal(err)
	}
	if _, err = queue.CancelPending(ctx, id, []string{work.ID}); err != nil {
		t.Fatal(err)
	}
	before := hub.Seq()
	if err = create(); err != nil {
		t.Fatal(err)
	}
	if hub.Seq() == before {
		t.Fatal("clients did not hear of the goal")
	}
	view, err := e.GoalView(ctx, id)
	if err != nil || view == nil || view.SetBy != GoalSetByAgent || !view.Known || view.State != GoalIdle {
		t.Fatalf("%+v %v", view, err)
	}
	if _, err = e.ReserveGoal(ctx, id, "another", ""); err == nil {
		t.Fatal("the goal of the agent was replaced without a question")
	}
	release, err := e.ReserveGoal(ctx, id, "another", view.Goal.ID)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// A steered goal whose task commit was lost is offered again; the second time
// changes nothing.
func TestStoredGoalInputIsNotSetAgain(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	run, err := e.Store.StartRun(ctx, id, "work")
	if err != nil {
		t.Fatal(err)
	}
	message := store.Message{Role: "user", Text: " a goal \nof two lines[host lines]", Source: store.Source{Kind: "owner", Via: "local", Goal: true, HostTextAt: 21}}
	for i := range 2 {
		var stored int64
		if err = e.storeInput(ctx, id, "task:w1", message, func(m store.Message) (err error) {
			stored, err = e.Store.AppendRunMessage(ctx, run, "task:w1", m)
			return err
		}); err != nil || (stored > 0) != (i == 0) {
			t.Fatal(i, stored, err)
		}
	}
	view, err := e.GoalView(ctx, id)
	if err != nil || view.Goal.Objective != "a goal \nof two lines" || view.State != GoalActive {
		t.Fatalf("%+v %v", view, err)
	}
	// Another goal of the queue would find this one: it fails closed, with its message.
	message.Text, message.Source.HostTextAt = "another", 0
	if err = e.storeInput(ctx, id, "task:w2", message, func(m store.Message) error {
		_, err := e.Store.AppendRunMessage(ctx, run, "task:w2", m)
		return err
	}); err == nil {
		t.Fatal("replaced without a question")
	}
	if history, err := e.Store.Messages(ctx, id); err != nil || len(history) != 2 {
		t.Fatal(history, err)
	}
}

// Only the owner's Clear of the very goal that is accounted for is let through.
func TestAccountingFailsForAnyOtherGoalChange(t *testing.T) {
	ctx := context.Background()
	usage := &provider.Usage{TotalTokens: 1}
	for name, change := range map[string]func(e *Engine, id string, view *harness.View) error{
		"cleared": func(e *Engine, id string, view *harness.View) error { _, err := view.GoalClear(ctx, true); return err },
		"completed": func(e *Engine, id string, view *harness.View) error {
			_, err := view.GoalComplete(ctx, true)
			return err
		},
		"cleared and set anew": func(e *Engine, id string, view *harness.View) error {
			if _, err := view.GoalClear(ctx, true); err != nil {
				return err
			}
			_, err := view.GoalCreate(ctx, "another", 0, true)
			return err
		},
		"gone": func(e *Engine, id string, view *harness.View) error {
			_, err := e.Store.DeleteStatePrefix(ctx, "harness/")
			return err
		},
	} {
		e, id, _ := harnessTestEngine(t, nil)
		view, err := e.Harness.View(id, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = view.GoalCreate(ctx, "a goal", 0, true); err != nil {
			t.Fatal(err)
		}
		target, err := e.GoalUsageTarget(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err = change(e, id, view); err != nil {
			t.Fatal(name, err)
		}
		if err = e.AccountGoalUsage(ctx, id, target, usage); (err == nil) != (name == "cleared") {
			t.Fatal(name, err)
		}
	}
}

// The request to resume is stored before its message. A restart between the
// two sends one message; Pause and Clear take back one that no run has read.
func TestResumeMessageAfterARestartAndTakenBack(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e}) // never started: work stays queued
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	goal, err := e.createGoal(ctx, id, "a goal", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	pending := func(want int) {
		t.Helper()
		items, err := queue.QueueItems(ctx, id)
		if err != nil || len(items) != want {
			t.Fatalf("%d queued, want %d: %+v %v", len(items), want, items, err)
		}
	}
	if err = e.ResumeGoalWork(ctx, id); err != nil {
		t.Fatal(err)
	}
	pending(0)
	for range 2 {
		if err = e.RecoverContinual(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pending(1)
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID); err != nil {
		t.Fatal(err)
	}
	pending(1)
	if err = e.PauseOwnerGoal(ctx, id, goal.ID); err != nil {
		t.Fatal(err)
	}
	pending(0)
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID); err != nil {
		t.Fatal(err)
	}
	pending(1)
	if err = e.ClearOwnerGoal(ctx, id, goal.ID); err != nil {
		t.Fatal(err)
	}
	pending(0)
}
