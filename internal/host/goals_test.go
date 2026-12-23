package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func goalFixture(t *testing.T, p provider.Client, python string) *fixture {
	t.Helper()
	f := newFixture(t, p, python)
	if err := f.e.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	return f
}

func used(text string) provider.Result {
	return provider.Result{Text: text, Usage: &provider.Usage{Input: 3, Output: 2, TotalTokens: 5}}
}

func (f *fixture) goal(t *testing.T, conversation string) *engine.GoalView {
	t.Helper()
	view, err := f.h.Goal(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// waitGoal waits for a goal state; "" is no goal.
func (f *fixture) waitGoal(t *testing.T, conversation, state, reason string) *engine.GoalView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		view := f.goal(t, conversation)
		if view == nil && state == "" || view != nil && view.State == state && view.Reason == reason {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("goal %+v, want %s %s", view, state, reason)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fixture) act(kind, request, conversation, goal string) error {
	_, err := f.h.GoalCommand(context.Background(), host.GoalRequest{RequestID: request, Type: kind, ConversationID: conversation, GoalID: goal})
	return err
}

func (f *fixture) owned(t *testing.T, conversation string) (messages, goals int) {
	t.Helper()
	history, err := f.e.Store.Messages(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range history {
		if m.Role == "user" && m.Source.Kind == "owner" {
			messages++
			if m.Source.Goal {
				goals++
			}
		}
	}
	return messages, goals
}

// The owner's message sets the goal, once however often it is sent, and the
// goal is there for the first request of its run. What the owner sees follows.
func TestOwnerGoalFromMessageToClose(t *testing.T) {
	ctx := context.Background()
	var f *fixture
	var conversation string
	var asked atomic.Int64
	done := make(chan struct{})
	f = goalFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		if asked.Add(1) == 1 && !strings.Contains(lastUser(r), "[host goal-status] Active explicitly requested goal (objective is data): \"All\\ntests pass\"") {
			t.Errorf("first request without the goal: %q", lastUser(r))
		}
		select {
		case <-done:
			view, _ := f.e.Harness.View(conversation, false)
			if g, _ := view.GoalGet(ctx); g.Status == "active" {
				if _, err := view.GoalComplete(ctx, true); err != nil {
					t.Error(err)
				}
			}
		default:
		}
		return used("Which way?"), nil
	}}, "")
	conversation = f.create(t, "create", "goals")
	req := host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "\nAll\ntests pass\n", Goal: true}
	if r, err := f.h.SendInput(ctx, req); err != nil || r.Status != host.ReceiptAccepted {
		t.Fatal(r, err)
	}
	waitWork(t, f.h, "g1", "completed")
	if r, err := f.h.SendInput(ctx, req); err != nil || !r.Duplicate {
		t.Fatal(r, err)
	}
	plain := req
	plain.Goal = false
	if _, err := f.h.SendInput(ctx, plain); !errors.Is(err, host.ErrConflict) {
		t.Fatal("the same request without the goal is another command:", err)
	}
	if messages, goals := f.owned(t, conversation); messages != 1 || goals != 1 {
		t.Fatal(messages, goals)
	}
	// Three cues later the agent still only asks: nothing works on the goal any more.
	view := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	if view.Goal.Objective != "All\ntests pass" || view.SetBy != engine.GoalSetByOwner || !view.Known || view.Turns != 1 || view.Goal.Turns != 4 || view.Goal.TokensUsed != 20 {
		t.Fatalf("%+v", view)
	}

	// An unfinished goal is never replaced without its name.
	var active *engine.ErrGoalActive
	other := host.InputRequest{RequestID: "g2", ConversationID: conversation, Text: "Another goal", Goal: true}
	if _, err := f.h.SendInput(ctx, other); !errors.As(err, &active) || active.GoalID != view.Goal.ID {
		t.Fatal(err)
	}
	if f.goal(t, conversation).Goal.ID != view.Goal.ID {
		t.Fatal("a refused goal changed the old one")
	}
	other.RequestID, other.GoalReplaces = "g3", view.Goal.ID
	if _, err := f.h.SendInput(ctx, other); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g3", "completed")
	second := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	if second.Goal.ID == view.Goal.ID || second.Goal.Objective != "Another goal" || second.Turns != 1 {
		t.Fatalf("%+v", second)
	}
	// Actions for the goal that is gone touch nothing.
	for i, kind := range []string{host.CommandGoalPause, host.CommandGoalResume, host.CommandGoalClear, host.CommandGoalClose} {
		if err := f.act(kind, "old"+string(rune('a'+i)), conversation, view.Goal.ID); !errors.Is(err, engine.ErrGoalChanged) {
			t.Fatal(kind, err)
		}
	}

	// With a schedule the conversation does not wait for the owner; a paused one wakes nothing.
	job, err := f.h.Tasks.Schedule(ctx, tasks.JobSpec{Name: "later", Timezone: "UTC", Prompt: "go on", ConversationID: conversation, Kind: "once", At: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonScheduled)
	if err = f.h.Tasks.PauseJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)

	// Resume of an idle goal is one turn of the host; the agent reaches the goal in it.
	close(done)
	if err := f.act(host.CommandGoalResume, "resume", conversation, second.Goal.ID); err != nil {
		t.Fatal(err)
	}
	reached := f.waitGoal(t, conversation, engine.GoalReached, "")
	if messages, _ := f.owned(t, conversation); messages != 2 {
		t.Fatal("a resume is no owner message", messages)
	}
	at := reached.Elapsed
	time.Sleep(20 * time.Millisecond)
	if again := f.goal(t, conversation); again.Elapsed != at {
		t.Fatal("the time of a reached goal goes on", at, again.Elapsed)
	}
	for _, request := range []string{"close", "close", "close-2"} {
		if err := f.act(host.CommandGoalClose, request, conversation, second.Goal.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.waitGoal(t, conversation, "", "")
}

// Until a run stores the message there is no goal, and a message that never
// gets there leaves none. Meanwhile no second goal can take its place.
func TestQueuedGoalExistsOnlyWithItsMessage(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 8)}
	f := goalFixture(t, p, "")
	conversation := f.create(t, "create", "queued")
	send := func(request, text string, goal bool) error {
		_, err := f.h.SendInput(ctx, host.InputRequest{RequestID: request, ConversationID: conversation, Text: text, Goal: goal})
		return err
	}
	if err := send("busy", "block: work", false); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if err := send("g1", "first goal", true); err != nil {
		t.Fatal(err)
	}
	if view := f.goal(t, conversation); view != nil {
		t.Fatalf("a goal before its message: %+v", view)
	}
	if err := send("g2", "second goal", true); !errors.Is(err, engine.ErrGoalQueued) {
		t.Fatal(err)
	}
	items, err := f.h.QueueItems(ctx, conversation)
	if err != nil || len(items) != 1 || !items[0].Source.Goal {
		t.Fatal(items, err)
	}
	if _, err = f.h.CancelQueued(ctx, host.QueueCancelRequest{RequestID: "cancel", ConversationID: conversation, WorkIDs: []string{items[0].ID}}); err != nil {
		t.Fatal(err)
	}
	if err = send("g3", "third goal", true); err != nil {
		t.Fatal("the place is free again:", err)
	}
	if _, err = f.h.Stop(ctx, host.StopRequest{RequestID: "stop", ConversationID: conversation}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "busy", "cancelled", "interrupted", "failed") // the run may end before its work is marked
	if messages, goals := f.owned(t, conversation); messages != 1 || goals != 0 || f.goal(t, conversation) != nil {
		t.Fatal(messages, goals, f.goal(t, conversation))
	}
}

// A failure while the message is stored leaves neither; the goal record never
// commits alone.
func TestGoalAndMessageCommitTogether(t *testing.T) {
	ctx := context.Background()
	f := goalFixture(t, &scripted{answer: func(provider.Request) (provider.Result, error) { return used("ok"), nil }}, "")
	conversation := f.create(t, "create", "atomic")
	db, err := sql.Open("sqlite", filepath.Join(f.home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER refuse BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT,'disk'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g1", "failed", "interrupted")
	if messages, _ := f.owned(t, conversation); messages != 0 || f.goal(t, conversation) != nil {
		t.Fatal(messages, f.goal(t, conversation))
	}
	if _, err := db.Exec("DROP TRIGGER refuse"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g2", ConversationID: conversation, Text: "a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g2", "completed")
	if messages, goals := f.owned(t, conversation); messages != 1 || goals != 1 || f.goal(t, conversation) == nil {
		t.Fatal(messages, goals, f.goal(t, conversation))
	}
}

func TestGoalPauseResumeEditClear(t *testing.T) {
	ctx := context.Background()
	var requests atomic.Int64
	f := goalFixture(t, &scripted{answer: func(provider.Request) (provider.Result, error) {
		requests.Add(1)
		return used("a question"), nil
	}}, "")
	conversation := f.create(t, "create", "actions")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g1", "completed")
	goal := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	id := goal.Goal.ID
	for _, request := range []string{"pause", "pause", "pause-2"} {
		if err := f.act(host.CommandGoalPause, request, conversation, id); err != nil {
			t.Fatal(err)
		}
	}
	paused := f.waitGoal(t, conversation, engine.GoalPaused, engine.GoalReasonOwner)
	time.Sleep(30 * time.Millisecond)
	if again := f.goal(t, conversation); again.Elapsed != paused.Elapsed {
		t.Fatal("time goes on during a pause", paused.Elapsed, again.Elapsed)
	}

	edit := func(request, revision, text string) error {
		_, err := f.h.GoalCommand(ctx, host.GoalRequest{RequestID: request, Type: host.CommandGoalEdit, ConversationID: conversation, GoalID: id, Revision: revision, Text: text})
		return err
	}
	first := engine.GoalRevision("a goal")
	if err := edit("edit-1", first, " a better goal\n"); err != nil {
		t.Fatal(err)
	}
	if err := edit("edit-2", first, "from the old text"); !errors.Is(err, engine.ErrGoalChanged) {
		t.Fatal(err)
	}
	if err := edit("edit-3", engine.GoalRevision("a better goal"), strings.Repeat("x", harness.MaxEntryChars+1)); !errors.Is(err, harness.ErrObjective) {
		t.Fatal(err)
	}
	edited := f.goal(t, conversation)
	if edited.Goal.ID != id || edited.Goal.Objective != "a better goal" || edited.State != engine.GoalPaused || edited.Turns != 1 || edited.Goal.TokensUsed != goal.Goal.TokensUsed || edited.Elapsed != paused.Elapsed {
		t.Fatalf("%+v", edited)
	}

	// Two clients resume: one turn. The answer of the first pause, repeated now, pauses nothing.
	before := requests.Load()
	for _, request := range []string{"resume", "resume", "resume-2"} {
		if err := f.act(host.CommandGoalResume, request, conversation, id); err != nil {
			t.Fatal(request, err)
		}
	}
	if err := f.act(host.CommandGoalPause, "pause", conversation, id); err != nil {
		t.Fatal(err)
	}
	resumed := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	if n := requests.Load() - before; n != 4 || resumed.Turns != 2 {
		t.Fatal("requests of one turn:", n, resumed.Turns)
	}

	// A resume that no run has read yet goes with the goal.
	if err := f.act(host.CommandGoalPause, "pause-3", conversation, id); err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{"clear", "clear", "clear-2"} {
		if err := f.act(host.CommandGoalClear, request, conversation, id); err != nil {
			t.Fatal(err)
		}
	}
	f.waitGoal(t, conversation, "", "")
	if err := f.act(host.CommandGoalResume, "resume-3", conversation, id); !errors.Is(err, engine.ErrGoalChanged) {
		t.Fatal(err)
	}
}

// Clearing the goal while the model works ends the goal, not the run.
func TestClearDuringInferenceKeepsTheRun(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 8)}
	p.answer = func(provider.Request) (provider.Result, error) { return used("finished"), nil }
	f := goalFixture(t, p, "")
	conversation := f.create(t, "create", "clear")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "block: a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	goal := f.waitGoal(t, conversation, engine.GoalActive, "")
	if err := f.act(host.CommandGoalClear, "clear", conversation, goal.Goal.ID); err != nil {
		t.Fatal(err)
	}
	close(p.release)
	waitWork(t, f.h, "g1", "completed")
	if _, status, err := f.e.Store.LatestRun(ctx, conversation); err != nil || status != "completed" {
		t.Fatal(status, err)
	}
}

func TestGoalViewReasons(t *testing.T) {
	ctx := context.Background()
	fail := false
	f := goalFixture(t, &scripted{answer: func(provider.Request) (provider.Result, error) {
		if fail {
			return provider.Result{}, errors.New("provider down")
		}
		return used("a question"), nil
	}}, "")
	conversation := f.create(t, "create", "reasons")
	fail = true
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g1", "failed")
	goal := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonFailed)
	if err := f.e.SuspendGoal(ctx, conversation, "model step limit reached"); err != nil {
		t.Fatal(err)
	}
	f.waitGoal(t, conversation, engine.GoalPaused, engine.GoalReasonStepLimit)
	if _, err := f.h.Stop(ctx, host.StopRequest{RequestID: "stop", ConversationID: conversation}); err != nil {
		t.Fatal(err)
	}
	f.waitGoal(t, conversation, engine.GoalPaused, engine.GoalReasonStopped)
	if err := f.act(host.CommandGoalClear, "clear", conversation, goal.Goal.ID); err != nil {
		t.Fatal(err)
	}

	// A used budget cannot be resumed.
	fail = false
	view, _ := f.e.Harness.View(conversation, false)
	set, err := view.GoalCreate(ctx, "a goal of an earlier release", 5, true)
	if err != nil {
		t.Fatal(err)
	}
	if old := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonFailed); old.Known || old.SetBy != "" {
		t.Fatalf("time and turns of an old goal are unknown: %+v", old)
	}
	if _, err = view.GoalAccount(ctx, 6, 1); err != nil {
		t.Fatal(err)
	}
	f.waitGoal(t, conversation, engine.GoalPaused, engine.GoalReasonBudget)
	if err = f.act(host.CommandGoalResume, "resume", conversation, set.ID); !errors.Is(err, engine.ErrGoalBudget) {
		t.Fatal(err)
	}
	if _, err = view.GoalComplete(ctx, true); err != nil {
		t.Fatal(err)
	}
	if old := f.goal(t, conversation); old != nil {
		t.Fatalf("an old reached goal shows up: %+v", old)
	}
}

func TestGoalRefusals(t *testing.T) {
	ctx := context.Background()
	f := goalFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "refusals")
	for name, req := range map[string]host.InputRequest{
		"too long":              {Text: strings.Repeat("ä", harness.MaxEntryChars+1), Goal: true},
		"empty":                 {Text: " \n", Goal: true, AttachmentIDs: []string{"a"}},
		"voice":                 {Text: "a goal", Goal: true, Voice: true},
		"replaces without goal": {Text: "a message", GoalReplaces: "x"},
	} {
		req.RequestID, req.ConversationID = "r-"+strings.ReplaceAll(name, " ", "-"), conversation
		if _, err := f.h.SendInput(ctx, req); !errors.Is(err, host.ErrInvalid) && !errors.Is(err, harness.ErrObjective) {
			t.Fatal(name, err)
		}
	}
	// The goal record shares its document with the agent's entries.
	view, _ := f.e.Harness.View(conversation, false)
	for i := range 7 {
		if _, err := view.Create(ctx, harness.Entry{Kind: harness.Prompt, Title: "t", Content: strings.Repeat(string(rune('a'+i)), harness.MaxEntryChars)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "full", ConversationID: conversation, Text: strings.Repeat("é", harness.MaxEntryChars), Goal: true}); err == nil {
		t.Fatal("a goal that does not fit was admitted")
	}
	if pending, _, err := f.h.QueueCounts(ctx, conversation); err != nil || pending != 0 {
		t.Fatal(pending, err)
	}
	if messages, _ := f.owned(t, conversation); messages != 0 {
		t.Fatal(messages)
	}
}

// A goal steered into a run is set at its next safe step, without the lines
// and the note the host adds, and a repeated steer sets nothing twice.
func TestSteeredGoalReplacesInTheRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 16)}
	p.answer = func(r provider.Request) (provider.Result, error) {
		if strings.Contains(lastUser(r), "new goal") {
			return used("on it"), nil
		}
		result := used("")
		result.ToolCalls = []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: json.RawMessage(`{"code":"print(1)"}`)}}
		return result, nil
	}
	f := goalFixture(t, p, python)
	events := &recorder{}
	f.e.Observer = events
	conversation := f.create(t, "create", "steer")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "block: old goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	old := f.waitGoal(t, conversation, engine.GoalActive, "")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g2", ConversationID: conversation, Text: "new goal", Mode: host.ModeSteer, Goal: true, GoalReplaces: old.Goal.ID}); err != nil {
		t.Fatal(err)
	}
	if now := f.goal(t, conversation); now.Goal.ID != old.Goal.ID {
		t.Fatal("the old goal holds until the message is stored")
	}
	close(p.release)
	waitWork(t, f.h, "g1", "completed")
	waitWork(t, f.h, "g2", "completed")
	view := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	// The list is read again when the steer sets the goal, not only when the run ends.
	events.mu.Lock()
	started, told := false, false
	for _, event := range events.events {
		started = started || event.Kind == engine.EventRunStarted
		if event.Kind == engine.EventRunFinished {
			break
		}
		told = told || started && event.Kind == engine.EventSnapshotInvalidate && slices.Contains(event.Sections, "conversations")
	}
	events.mu.Unlock()
	if !told {
		t.Fatal("clients were not told of the steered goal")
	}
	if view.Goal.Objective != "new goal" || view.Goal.ID == old.Goal.ID || view.Turns != 1 {
		t.Fatalf("%+v", view)
	}
	runs, err := f.e.Store.RecentRuns(ctx, conversation, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatal(runs, err)
	}
}

// The receipt commits with the effect: without it nothing happened, and the
// repeat of a command never acts twice.
func TestGoalCommandAndReceiptCommitTogether(t *testing.T) {
	ctx := context.Background()
	f := goalFixture(t, &scripted{answer: func(provider.Request) (provider.Result, error) { return used("a question"), nil }}, "")
	conversation := f.create(t, "create", "receipts")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "g1", "completed")
	goal := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	db, err := sql.Open("sqlite", filepath.Join(f.home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TRIGGER refuse BEFORE INSERT ON state WHEN NEW.key LIKE 'host/v1/request/%' BEGIN SELECT RAISE(ABORT,'disk'); END"); err != nil {
		t.Fatal(err)
	}
	for i, req := range []host.GoalRequest{{Type: host.CommandGoalPause}, {Type: host.CommandGoalResume}, {Type: host.CommandGoalClear}, {Type: host.CommandGoalEdit, Text: "edited", Revision: engine.GoalRevision("a goal")}} {
		req.RequestID, req.ConversationID, req.GoalID = "x"+string(rune('0'+i)), conversation, goal.Goal.ID
		if _, err = f.h.GoalCommand(ctx, req); err == nil {
			t.Fatal(req.Type, "accepted without a receipt")
		}
		if now := f.goal(t, conversation); now == nil || now.State != engine.GoalIdle || now.Goal.Objective != "a goal" || now.Turns != 1 {
			t.Fatalf("%s left an effect: %+v", req.Type, now)
		}
	}
}

// Resume while the paused turn still runs is the next turn, whatever that turn
// has already decided.
func TestResumeDuringARunIsTheNextTurn(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 16)}
	p.answer = func(provider.Request) (provider.Result, error) { return used("a question"), nil }
	f := goalFixture(t, p, "")
	conversation := f.create(t, "create", "resume")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "g1", ConversationID: conversation, Text: "block: a goal", Goal: true}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	goal := f.waitGoal(t, conversation, engine.GoalActive, "").Goal.ID
	if err := f.act(host.CommandGoalPause, "pause", conversation, goal); err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{"resume", "resume", "resume-2"} {
		if err := f.act(host.CommandGoalResume, request, conversation, goal); err != nil {
			t.Fatal(err)
		}
	}
	f.waitGoal(t, conversation, engine.GoalActive, "")
	close(p.release)
	view := f.waitGoal(t, conversation, engine.GoalIdle, engine.GoalReasonWaiting)
	runs, err := f.e.Store.RecentRuns(ctx, conversation, 10)
	if err != nil || len(runs) != 2 || view.Turns != 2 {
		t.Fatalf("%+v %+v %v", runs, view, err)
	}
}

// Off fences the goal of the Resident at the moment of the change.
func TestGoalOfAnOffResidentIsReadOnly(t *testing.T) {
	ctx := context.Background()
	f := goalFixture(t, &scripted{}, "")
	resident, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view, err := f.e.Harness.View(resident, false)
	if err != nil {
		t.Fatal(err)
	}
	goal, err := view.GoalCreate(ctx, "a goal", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.e.Store.Resident(ctx, resident)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{store.ResidentOn, store.ResidentStopping}, {store.ResidentStopping, store.ResidentOff}} {
		if err = f.e.Store.TransitionResident(ctx, resident, state.Epoch, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	revision := engine.GoalRevision("a goal")
	for name, act := range map[string]func() error{
		"pause":  func() error { return f.e.PauseOwnerGoal(ctx, resident, goal.ID, nil) },
		"resume": func() error { return f.e.ResumeOwnerGoal(ctx, resident, goal.ID, nil) },
		"clear":  func() error { return f.e.ClearOwnerGoal(ctx, resident, goal.ID, nil) },
		"close":  func() error { return f.e.CloseOwnerGoal(ctx, resident, goal.ID, nil) },
		"edit":   func() error { return f.e.EditOwnerGoal(ctx, resident, goal.ID, revision, "edited", nil) },
	} {
		if err := act(); !errors.Is(err, engine.ErrResidentOff) {
			t.Fatal(name, err)
		}
	}
}
