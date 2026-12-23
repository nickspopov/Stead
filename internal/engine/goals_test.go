package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	// The release before this one records no wake; one of another goal can be left.
	if err = e.writeContinual(ctx, continualKey("goal-wake", id), goalWake{GoalID: "old", ID: "old"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = e.RecoverContinual(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pending(1)
	items, err := queue.QueueItems(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	stored := errors.New("stored")
	if err = e.storeInput(ctx, id, "task:"+items[0].ID, store.Message{Role: "user", Text: items[0].Prompt, Source: items[0].Source}, func(store.Message) error { return stored }); !errors.Is(err, stored) {
		t.Fatal("the resume was dropped:", err)
	}
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	pending(1)
	if err = e.PauseOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	pending(0)
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	pending(1)
	if err = e.ClearOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	pending(0)
}

// A worker can have claimed the resume message before Pause, Clear or another
// goal: the message is then not stored and no run starts.
func TestClaimedResumeOfAGoalThatNoLongerWaits(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(e *Engine, id, goal string) error{
		"paused":  func(e *Engine, id, goal string) error { return e.PauseOwnerGoal(ctx, id, goal, nil) },
		"cleared": func(e *Engine, id, goal string) error { return e.ClearOwnerGoal(ctx, id, goal, nil) },
		"replaced": func(e *Engine, id, goal string) error {
			if err := e.ClearOwnerGoal(ctx, id, goal, nil); err != nil {
				return err
			}
			_, err := e.createGoal(ctx, id, "another", 0, true)
			return err
		},
		"still waits": func(*Engine, string, string) error { return nil },
	} {
		calls := 0
		e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
			calls++
			return goalText("a question"), nil
		}))
		queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { queue.Close() })
		e.Tasks = queue
		goal, err := e.createGoal(ctx, id, "a goal", 0, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.ResumeOwnerGoal(ctx, id, goal.ID, nil); err != nil {
			t.Fatal(err)
		}
		items, err := queue.QueueItems(ctx, id)
		if err != nil || len(items) != 1 {
			t.Fatal(items, err)
		}
		if err = change(e, id, goal.ID); err != nil {
			t.Fatal(name, err)
		}
		answer, started, err := e.TryRespondInput(ctx, id, "task:"+items[0].ID, items[0].Prompt)
		run, _, runErr := e.Store.LatestRun(ctx, id)
		if waits := name == "still waits"; err != nil || runErr != nil || !started || (calls > 0) != waits || (run != "") != waits || (answer != "") != waits {
			t.Fatal(name, answer, started, calls, run, err, runErr)
		}
	}
}

// Clear against the accounting of a request, and Stop against a goal that
// replaces the old one: neither fails the run nor mixes the two goals.
func TestGoalChangesDoNotInterleave(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	run, err := e.Store.StartRun(ctx, id, "work")
	if err != nil {
		t.Fatal(err)
	}
	both := func(a, b func() error) {
		t.Helper()
		start, errs := make(chan struct{}), make(chan error, 2)
		for _, f := range []func() error{a, b} {
			go func() { <-start; errs <- f() }()
		}
		close(start)
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 300 {
		goal, err := e.createGoal(ctx, id, "a goal", 0, true)
		if err != nil {
			t.Fatal(err)
		}
		target, err := e.GoalUsageTarget(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		both(func() error { return e.ClearOwnerGoal(ctx, id, goal.ID, nil) },
			func() error { return e.AccountGoalUsage(ctx, id, target, &provider.Usage{TotalTokens: 1}) })
		if goal, err = e.createGoal(ctx, id, "an old goal", 0, true); err != nil {
			t.Fatal(err)
		}
		message := store.Message{Role: "user", Text: "a new goal", Source: store.Source{Kind: "owner", Goal: true, GoalReplaces: goal.ID}}
		key := fmt.Sprintf("task:%d", i)
		both(func() error { return e.SuspendGoal(ctx, id, suspendedByStop) },
			func() error {
				return e.storeInput(ctx, id, key, message, func(m store.Message) error {
					_, err := e.Store.AppendRunMessage(ctx, run, key, m)
					return err
				})
			})
		view, err := e.GoalView(ctx, id)
		if err != nil || view.Goal.Objective != "a new goal" || !view.Known || view.SetBy != GoalSetByOwner {
			t.Fatalf("%+v %v", view, err)
		}
		if err = e.ClearOwnerGoal(ctx, id, view.Goal.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// The owner pauses or clears the goal after a run decided to go on: the run
// ends with its answer and gets no cue.
func TestPauseBeforeTheCueEndsTheRun(t *testing.T) {
	ctx := context.Background()
	for _, act := range []func(e *Engine, id, goal string) error{
		func(e *Engine, id, goal string) error { return e.PauseOwnerGoal(ctx, id, goal, nil) },
		func(e *Engine, id, goal string) error { return e.ClearOwnerGoal(ctx, id, goal, nil) },
	} {
		calls := 0
		e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
			calls++
			return goalText("Half done."), nil
		}))
		goal, err := e.createGoal(ctx, id, "a goal", 0, true)
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		answer, err := e.respondSteered(ctx, id, "go", nil, nil, "", func(_ context.Context, _ string, closing bool) (bool, error) {
			if calls == 1 && !closing {
				return false, act(e, id, goal.ID) // GoalContinuation has said yes
			}
			closed = closed || closing
			return false, nil
		})
		if err != nil || answer != "Half done." || calls != 1 || !closed || len(continuationCues(t, e, id)) != 0 {
			t.Fatal(answer, err, calls, closed, continuationCues(t, e, id))
		}
	}
}

// A step that saw the old text cannot reach the edited goal.
func TestCompleteIsForTheTextTheStepSaw(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	goal, err := e.createGoal(ctx, id, "do one thing", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	complete := func(seen *harness.Goal) error {
		_, err := e.harnessCapability(context.WithValue(ctx, goalSeenKey{}, &goalSeen{seen}), id, "goals.complete", json.RawMessage(`{"achieved":true}`))
		return err
	}
	_, seen, err := e.goalPrompt(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.EditOwnerGoal(ctx, id, goal.ID, GoalRevision("do one thing"), "do two things", nil); err != nil {
		t.Fatal(err)
	}
	if err = complete(seen); err == nil || !strings.Contains(err.Error(), "next step") {
		t.Fatal(err)
	}
	if _, seen, err = e.goalPrompt(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = complete(seen); err != nil {
		t.Fatal(err)
	}
	// A goal set and reached within one step, with an edit of the owner between.
	step := context.WithValue(ctx, goalSeenKey{}, &goalSeen{seen})
	if goal, err = e.createGoal(step, id, "a small thing", 0, true); err != nil {
		t.Fatal(err)
	}
	if err = e.EditOwnerGoal(ctx, id, goal.ID, GoalRevision("a small thing"), "a larger thing", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = e.completeGoal(step, id, true); err == nil {
		t.Fatal("reached with a text that the step has not seen")
	}
	if _, err = e.harnessCapability(step, id, "goals.get", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = e.completeGoal(step, id, true); err != nil {
		t.Fatal(err)
	}
}

// A claimed wake does not come back to life with the next Resume: one of the
// two messages starts a run.
func TestOnlyTheLatestResumeRuns(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) { return goalText("a question"), nil }))
	path := filepath.Join(t.TempDir(), "tasks.db")
	queue, err := tasks.Open(tasks.Config{Path: path, Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	goal, err := e.createGoal(ctx, id, "a goal", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	first, err := queue.QueueItems(ctx, id)
	if err != nil || len(first) != 1 {
		t.Fatal(first, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE work SET status='running' WHERE id=?`, first[0].ID); err != nil { // claimed
		t.Fatal(err)
	}
	if err = e.PauseOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err = e.ResumeOwnerGoal(ctx, id, goal.ID, nil); err != nil {
		t.Fatal(err)
	}
	second, err := queue.QueueItems(ctx, id)
	if err != nil || len(second) != 1 || second[0].ID == first[0].ID {
		t.Fatal(second, err)
	}
	for i, item := range []tasks.QueuedWork{first[0], second[0]} {
		if _, _, err = e.TryRespondInput(ctx, id, "task:"+item.ID, item.Prompt); err != nil {
			t.Fatal(err)
		}
		if runs, err := e.Store.RecentRuns(ctx, id, 10); err != nil || len(runs) != i {
			t.Fatal(i, runs, err)
		}
	}
}

// The request of a live run on its way is no unknown use: a pause can be taken
// back. Once the run ends without an answer it is, and the clock stops.
func TestBudgetWhileARequestIsOnItsWay(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var id, goal string
	e, id, _ = harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		if err := e.PauseOwnerGoal(ctx, id, goal, nil); err != nil {
			t.Error(err)
		}
		if view, err := e.GoalView(ctx, id); err != nil || view.Reason != GoalReasonOwner {
			t.Errorf("%+v %v", view, err)
		}
		if err := e.ResumeOwnerGoal(ctx, id, goal, nil); err != nil {
			t.Error("resume during a request:", err)
		}
		return provider.Result{}, errors.New("provider down")
	}))
	created, err := e.createGoal(ctx, id, "a goal", 100, true)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks, goal = queue, created.ID
	if _, err = e.Respond(ctx, id, "go"); err == nil {
		t.Fatal("the provider failed")
	}
	first, err := e.GoalView(ctx, id)
	if err != nil || first.Reason != GoalReasonBudget {
		t.Fatalf("%+v %v", first, err)
	}
	time.Sleep(20 * time.Millisecond)
	if again, err := e.GoalView(ctx, id); err != nil || again.Elapsed != first.Elapsed {
		t.Fatal(first.Elapsed, again.Elapsed, err)
	}
	// The resume that waited has nothing left to spend: no run, not a failed one.
	items, err := queue.QueueItems(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatal(items)
	}
	for _, item := range items {
		if _, _, err = e.TryRespondInput(ctx, id, "task:"+item.ID, item.Prompt); err != nil {
			t.Fatal(err)
		}
	}
	if runs, err := e.Store.RecentRuns(ctx, id, 10); err != nil || len(runs) != 1 {
		t.Fatal(len(items), runs, err)
	}
}

// A used budget stops the clock; the probe of a watch is no work on the goal.
func TestBudgetStopsTheClockAndWatchProbesDoNotCount(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	path := filepath.Join(t.TempDir(), "tasks.db")
	queue, err := tasks.Open(tasks.Config{Path: path, Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	if _, err = e.createGoal(ctx, id, "a goal", 5, true); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,kind) VALUES('probe',?,'','running',1,1,'watch')`, id); err != nil {
		t.Fatal(err)
	}
	if view, err := e.GoalView(ctx, id); err != nil || view.State != GoalIdle {
		t.Fatalf("%+v %v", view, err)
	}
	target, err := e.GoalUsageTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.AccountGoalUsage(ctx, id, target, &provider.Usage{TotalTokens: 6}); err != nil {
		t.Fatal(err)
	}
	first, err := e.GoalView(ctx, id)
	if err != nil || first.Reason != GoalReasonBudget {
		t.Fatalf("%+v %v", first, err)
	}
	time.Sleep(20 * time.Millisecond)
	if again, err := e.GoalView(ctx, id); err != nil || again.Elapsed != first.Elapsed {
		t.Fatal(first.Elapsed, again.Elapsed, err)
	}
}

// A goal is set only under the lock that Stop, Pause and accounting hold while
// they rewrite the record of the old one.
func TestGoalIsSetUnderTheGoalLock(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	set := make(chan error, 1)
	e.mu.Lock()
	go func() {
		_, err := e.createGoal(ctx, id, "a goal", 0, true)
		set <- err
	}()
	select {
	case err := <-set:
		e.mu.Unlock()
		t.Fatal("set while another change held the lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	e.mu.Unlock()
	if err := <-set; err != nil {
		t.Fatal(err)
	}
}
