package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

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
