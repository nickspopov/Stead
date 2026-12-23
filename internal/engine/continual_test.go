package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func requestedGoal(t *testing.T, e *Engine, id string, budget int64) *harness.Goal {
	t.Helper()
	view, err := e.Harness.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	g, err := view.GoalCreate(context.Background(), "Finish the explicitly requested task", budget, true)
	if err != nil {
		t.Fatal(err)
	}
	return g
}
func TestContinualGoalUsageBudgetAndCompletion(t *testing.T) {
	ctx := context.Background()
	e, id, other := harnessTestEngine(t, nil)
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatalf("implicit goal: %v %v", yes, err)
	}
	g := requestedGoal(t, e, id, 10)
	target, err := e.GoalUsageTarget(ctx, id)
	if err != nil || target != g.ID {
		t.Fatal(target, err)
	}
	if err = e.AccountGoalUsage(ctx, id, target, &provider.Usage{Input: 4, Output: 2, TotalTokens: 6}); err != nil {
		t.Fatal(err)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal(yes, err)
	}
	target, err = e.GoalUsageTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.AccountGoalUsage(ctx, id, target, &provider.Usage{Input: 3, Output: 2, TotalTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if yes, reason, err := e.GoalContinuation(ctx, id); err != nil || yes || reason != "token budget exhausted" {
		t.Fatal(yes, reason, err)
	}
	if _, err = e.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatalf("overspend allowed: %v", err)
	}
	view, _ := e.Harness.View(id, false)
	actual, err := view.GoalGet(ctx)
	if err != nil || actual.TokensUsed != 11 || actual.Turns != 2 || actual.Status != "active" {
		t.Fatalf("%+v %v", actual, err)
	}
	if prompt, err := e.GoalPrompt(ctx, other); err != nil || prompt != "" {
		t.Fatal("foreign goal", prompt, err)
	}
	if _, err = view.GoalComplete(ctx, true); err != nil {
		t.Fatal(err)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatal("completed continued", yes, err)
	}
}
func TestContinualUnknownUsageIsNotZeroAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	g := requestedGoal(t, e, id, 100)
	target, err := e.GoalUsageTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.AccountGoalUsage(ctx, id, target, nil); err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Harness: e.Harness}
	if yes, reason, err := restarted.GoalContinuation(ctx, id); err != nil || yes || reason != "token budget usage unknown" {
		t.Fatal(yes, reason, err)
	}
	prompt, err := restarted.GoalPrompt(ctx, id)
	if err != nil || !strings.Contains(prompt, "total usage unknown") {
		t.Fatal(prompt, err)
	}
	view, _ := e.Harness.View(id, false)
	actual, _ := view.GoalGet(ctx)
	if actual.ID != g.ID || actual.TokensUsed != 0 || actual.Turns != 1 || actual.Status != "active" {
		t.Fatalf("%+v", actual)
	}
	if _, err = restarted.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatal(err)
	}
}
func TestContinualCrashReservationStopAndNewGoalIsolation(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	requestedGoal(t, e, id, 100)
	if _, err := e.GoalUsageTarget(ctx, id); err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Harness: e.Harness}
	if _, err := restarted.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatal("crash usage assumed zero", err)
	}
	view, _ := e.Harness.View(id, false)
	if _, err := view.GoalComplete(ctx, true); err != nil {
		t.Fatal(err)
	}
	requestedGoal(t, e, id, 100)
	if yes, _, err := restarted.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal("old goal sidecar leaked", yes, err)
	}
	if err := restarted.SuspendGoal(ctx, id, "owner stopped"); err != nil {
		t.Fatal(err)
	}
	if yes, reason, err := restarted.GoalContinuation(ctx, id); err != nil || yes || reason != "owner stopped" {
		t.Fatal(yes, reason, err)
	}
	if err := restarted.ResumeGoal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if yes, _, err := restarted.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal(yes, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if yes, _, err := restarted.GoalContinuation(cancelled, id); yes || !errors.Is(err, context.Canceled) {
		t.Fatal(yes, err)
	}
}
func TestContinualMalformedRuntimeStateFailsClosed(t *testing.T) {
	e, id, _ := harnessTestEngine(t, nil)
	requestedGoal(t, e, id, 50)
	if err := e.Store.PutState(context.Background(), continualKey("goal", id), json.RawMessage(`{"unknown":true}`)); err != nil {
		t.Fatal(err)
	}
	if yes, _, err := e.GoalContinuation(context.Background(), id); err == nil || yes {
		t.Fatal(yes, err)
	}
}
func TestContinualRuntimeWithoutHarnessDoesNotCreateGoal(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{Store: db}
	if target, err := e.GoalUsageTarget(context.Background(), "session"); err != nil || target != "" {
		t.Fatal(target, err)
	}
	if prompt, err := e.GoalPrompt(context.Background(), "session"); err != nil || prompt != "" {
		t.Fatal(prompt, err)
	}
}

func configureContinualKernel(t *testing.T, e *Engine) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.Python = python
	e.Config.KernelScript = script
	e.Config.MaxSteps = 8
}
func continualTool(id, code string) provider.Result {
	args, _ := json.Marshal(map[string]string{"code": code})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: id, Name: "python_repl", Arguments: args}}, Usage: &provider.Usage{Input: 7, Output: 3, TotalTokens: 10}}
}
func TestContinualActualEngineGoalContinuesUntilExplicitCompletion(t *testing.T) {
	ctx := context.Background()
	calls := 0
	finalCutoffs := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		switch calls {
		case 1:
			return continualTool("create", `import stead; print(stead.call("goals.create", objective="Finish the explicit requested work", token_budget=200, user_requested=True))`), nil
		case 2:
			if latest := r.Messages[len(r.Messages)-1].Text; !strings.Contains(latest, "[host goal-status] Active explicitly requested goal") || !strings.Contains(latest, "Finish the explicit requested work") || strings.Contains(r.System, "Finish the explicit requested work") {
				t.Fatal("active objective absent from the latest message or still in the system prompt")
			}
			return provider.Result{Text: "premature candidate", Usage: &provider.Usage{Input: 7, Output: 3, TotalTokens: 10}}, nil
		case 3:
			found := false
			for _, m := range r.Messages {
				if m.Role == "assistant" && m.Text == "premature candidate" {
					found = true
				}
			}
			if !found {
				t.Fatal("continuation lost candidate history")
			}
			return continualTool("complete", `print(stead.call("goals.complete", achieved=True))`), nil
		case 4:
			return provider.Result{Text: "verified final", Usage: &provider.Usage{Input: 7, Output: 3, TotalTokens: 10}}, nil
		default:
			t.Fatal("completed goal continued")
			return provider.Result{}, nil
		}
	}))
	configureContinualKernel(t, e)
	answer, err := e.respondSteered(ctx, id, "Explicit owner request: create a goal and finish the work", nil, nil, "", func(_ context.Context, _ string, final bool) (bool, error) {
		if final {
			finalCutoffs++
		}
		return false, nil
	})
	if err != nil || answer != "verified final" || calls != 4 || finalCutoffs != 1 {
		t.Fatal(answer, err, calls, finalCutoffs)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g == nil || g.Status != "completed" || g.TokensUsed != 20 || g.Turns != 2 {
		t.Fatalf("%+v %v", g, err)
	}
}
func TestContinualActualEngineUnknownBudgetStopsToolLoop(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return continualTool("create", `import stead; print(stead.call("goals.create", objective="Explicit requested work", token_budget=100, user_requested=True))`), nil
		}
		if calls == 2 {
			result := continualTool("work", `print("work attempted")`)
			result.Usage = nil
			return result, nil
		}
		t.Fatal("unknown budget allowed further inference")
		return provider.Result{}, nil
	}))
	configureContinualKernel(t, e)
	_, err := e.Respond(ctx, id, "Explicitly create goal for this work")
	if !errors.Is(err, ErrGoalBudget) || calls != 2 {
		t.Fatal(err, calls)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g == nil || g.Status != "active" || g.TokensUsed != 0 || g.Turns != 1 {
		t.Fatalf("%+v %v", g, err)
	}
}
func TestContinualActualEngineStopDoesNotContinueOrComplete(t *testing.T) {
	ctx := context.Background()
	calls := 0
	var e *Engine
	var id string
	p := harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return continualTool("create", `import stead; print(stead.call("goals.create", objective="Explicit requested work", token_budget=100, user_requested=True))`), nil
		}
		if err := e.Cancel(id); err != nil {
			t.Fatal(err)
		}
		return provider.Result{Text: "stale stopped candidate", Usage: &provider.Usage{Input: 7, Output: 3, TotalTokens: 10}}, nil
	})
	e, id, _ = harnessTestEngine(t, p)
	configureContinualKernel(t, e)
	if _, err := e.Respond(ctx, id, "Explicitly create goal for this work"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("Stop allowed continuation", calls)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatal(yes, err)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g == nil || g.Status != "active" || g.TokensUsed != 10 {
		t.Fatalf("Stop lost usage or completed goal: %+v %v", g, err)
	}
}

func TestContinualAuxiliaryInferenceAccountsGoalUsage(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return provider.Result{Text: "summary", Usage: &provider.Usage{Input: 3, Output: 2, TotalTokens: 5}}, nil
	}))
	requestedGoal(t, e, id, 5)
	result, err := e.CompleteGoal(ctx, id, provider.Request{ToolsDisabled: true})
	if err != nil || result.Text != "summary" || calls != 1 {
		t.Fatal(result, err, calls)
	}
	if _, err = e.CompleteGoal(ctx, id, provider.Request{ToolsDisabled: true}); !errors.Is(err, ErrGoalBudget) || calls != 1 {
		t.Fatal("auxiliary inference exceeded budget", err, calls)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g.TokensUsed != 5 || g.Turns != 1 || g.Status != "active" {
		t.Fatal(g, err)
	}
}

func TestContinualActualEngineStepLimitSuspendsAutonomousContinuation(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return provider.Result{Text: "unfinished candidate", Usage: &provider.Usage{Input: 1, TotalTokens: 1}}, nil
	}))
	requestedGoal(t, e, id, 0)
	e.Config.MaxSteps = 2
	if answer, err := e.Respond(ctx, id, "Continue my requested work"); err != nil || !strings.HasPrefix(answer, "unfinished candidate\n\n[host] Run stopped at the 2 model step limit") || !strings.Contains(answer, "goal's autonomous continuation is suspended") {
		t.Fatal(answer, err)
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatal("step limit failed to suspend", yes, err)
	}
	// A child result is a task input, not a new owner request to resume the goal.
	answer, started, err := e.TryRespondInput(ctx, id, "task:child-result", "Child completed its independent work")
	if err != nil || !started || answer != "unfinished candidate" || calls != 3 {
		t.Fatal(answer, started, err, calls)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g.Status != "active" {
		t.Fatal("limit falsely completed goal", g, err)
	}
}

func TestContinualSuspendedGoalAllowsDiscussionWithoutAccountingOrResume(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return provider.Result{Text: "answer to unrelated discussion", Usage: &provider.Usage{Input: 8, Output: 2, TotalTokens: 10}}, nil
	}))
	requestedGoal(t, e, id, 50)
	target, err := e.GoalUsageTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.AccountGoalUsage(ctx, id, target, nil); err != nil {
		t.Fatal(err)
	}
	if err = e.SuspendGoal(ctx, id, "explicit owner pause"); err != nil {
		t.Fatal(err)
	}
	var before goalRuntime
	if err = e.readContinual(ctx, continualKey("goal", id), &before); err != nil {
		t.Fatal(err)
	}
	answer, err := e.Respond(ctx, id, "Discuss an unrelated topic while my goal stays paused")
	if err != nil || answer != "answer to unrelated discussion" || calls != 1 {
		t.Fatal(answer, err, calls)
	}
	var after goalRuntime
	if err = e.readContinual(ctx, continualKey("goal", id), &after); err != nil {
		t.Fatal(err)
	}
	if after != before || !after.UsageUnknown || after.Suspended == "" {
		t.Fatal("discussion changed paused state", before, after)
	}
	view, _ := e.Harness.View(id, false)
	g, err := view.GoalGet(ctx)
	if err != nil || g.TokensUsed != 0 || g.Turns != 1 || g.Status != "active" {
		t.Fatal("discussion charged paused goal", g, err)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatal("discussion resumed goal", yes, err)
	}
	if err = e.ResumeGoal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = e.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatal("resume cleared unknown usage", err)
	}
}
func TestContinualSuspendedGoalPreservesInterruptedUsageReservation(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	requestedGoal(t, e, id, 50)
	if _, err := e.GoalUsageTarget(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := e.SuspendGoal(ctx, id, "owner stopped"); err != nil {
		t.Fatal(err)
	}
	var before goalRuntime
	if err := e.readContinual(ctx, continualKey("goal", id), &before); err != nil {
		t.Fatal(err)
	}
	if target, err := e.GoalUsageTarget(ctx, id); err != nil || target != "" {
		t.Fatal(target, err)
	}
	var after goalRuntime
	if err := e.readContinual(ctx, continualKey("goal", id), &after); err != nil {
		t.Fatal(err)
	}
	if after != before || !after.InFlight {
		t.Fatal("pause erased interrupted reservation", before, after)
	}
	if err := e.ResumeGoal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatal("resume bypassed interrupted usage", err)
	}
}

func TestContinualExplicitIdleResumeRunsOnceAfterStartup(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	answered := make(chan struct{}, 2)
	var e *Engine
	var id string
	e, id, _ = harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		if calls.Add(1) == 1 {
			if !strings.HasPrefix(r.Messages[len(r.Messages)-1].Text, "[host goal-resume]") {
				t.Fatal("resume missing explicit host event")
			}
			return continualTool("resume-complete", `import stead; print(stead.call("goals.complete",achieved=True))`), nil
		}
		answered <- struct{}{}
		return provider.Result{Text: "Explicitly resumed work completed", Usage: &provider.Usage{Input: 1, TotalTokens: 1}}, nil
	}))
	configureContinualKernel(t, e)
	requestedGoal(t, e, id, 0)
	if err := e.SuspendGoal(ctx, id, "explicit pause"); err != nil {
		t.Fatal(err)
	}
	if err := e.ResumeGoalWork(ctx, id); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tasks.db")
	q, err := tasks.Open(tasks.Config{Path: path, Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = q
	if err = e.RecoverContinual(ctx); err != nil {
		t.Fatal(err)
	}
	if err = e.RecoverContinual(ctx); err != nil {
		t.Fatal(err)
	}
	if err = q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-answered:
	case <-time.After(3 * time.Second):
		t.Fatal("explicit resume did not start work")
	}
	// Wait for the stable queued input to commit before reopening the task store.
	if err = q.Close(); err != nil {
		t.Fatal(err)
	}
	q, err = tasks.Open(tasks.Config{Path: path, Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = q
	defer q.Close()
	if err = e.RecoverContinual(ctx); err != nil {
		t.Fatal(err)
	}
	if err = q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = q.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("explicit resume replayed", calls.Load())
	}
	rows, _, err := e.Store.MessagesAfter(ctx, id, 0, 10, 64)
	if err != nil || len(rows) == 0 || rows[0].Source == nil || *rows[0].Source != (store.Source{Kind: "host", Event: "goal-resume", ID: rows[0].Source.ID, WorkID: rows[0].Source.WorkID}) || rows[0].Source.ID == "" || rows[0].Source.WorkID == "" {
		t.Fatalf("resume row %+v %v", rows, err)
	}
	// `stead goals resume` is a local owner action: its turn has no transport destination.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var destination string
	if err = db.QueryRow(`SELECT destination FROM work WHERE dedup_key LIKE 'goal-resume:%'`).Scan(&destination); err != nil || destination != "" {
		t.Fatalf("goal-resume destination %q %v", destination, err)
	}
}
func TestContinualIdleResumeIntentFencesAndBudget(t *testing.T) {
	for _, action := range []string{"stop", "pause", "clear", "unknown", "budget_unknown", "budget_exhausted", "interrupted_without_intent"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			calls := 0
			e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
				calls++
				return provider.Result{Text: "unexpected"}, nil
			}))
			budget := int64(0)
			if strings.HasPrefix(action, "budget_") {
				budget = 5
			}
			requestedGoal(t, e, id, budget)
			if action == "budget_unknown" {
				target, err := e.GoalUsageTarget(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if err = e.AccountGoalUsage(ctx, id, target, nil); err != nil {
					t.Fatal(err)
				}
			}
			if action == "budget_exhausted" {
				target, err := e.GoalUsageTarget(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if err = e.AccountGoalUsage(ctx, id, target, &provider.Usage{Input: 5, TotalTokens: 5}); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.SuspendGoal(ctx, id, "operator pause"); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(action, "budget_") {
				if err := e.ResumeGoalWork(ctx, id); !errors.Is(err, ErrGoalBudget) {
					t.Fatal(err)
				}
				var state goalRuntime
				if err := e.readContinual(ctx, continualKey("goal", id), &state); err != nil {
					t.Fatal(err)
				}
				if state.ResumeIntent != nil || state.Suspended == "" {
					t.Fatal("blocked resume changed state", state)
				}
				return
			}
			if action != "interrupted_without_intent" {
				if err := e.ResumeGoalWork(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			switch action {
			case "stop":
				if err := e.Cancel(id); err != nil {
					t.Fatal(err)
				}
			case "pause":
				if err := e.SuspendGoal(ctx, id, "pause again"); err != nil {
					t.Fatal(err)
				}
			case "clear":
				view, _ := e.Harness.View(id, false)
				if _, err := view.GoalClear(ctx, true); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				if err := e.advanceProcessGeneration(ctx, id); err != nil {
					t.Fatal(err)
				}
			case "interrupted_without_intent":
				if err := e.ResumeGoal(ctx, id); err != nil {
					t.Fatal(err)
				}
				if _, err := e.Store.StartRun(ctx, id, "prior unfinished work"); err != nil {
					t.Fatal(err)
				}
				if _, err := e.Store.RecoverInterrupted(ctx); err != nil {
					t.Fatal(err)
				}
			}
			q, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			e.Tasks = q
			defer q.Close()
			if err = e.RecoverContinual(ctx); err != nil {
				t.Fatal(err)
			}
			if err = q.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err = q.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if calls != 0 {
				t.Fatal("suppressed resume ran inference", calls)
			}
			var state goalRuntime
			if err = e.readContinual(ctx, continualKey("goal", id), &state); err != nil {
				t.Fatal(err)
			}
			if state.ResumeIntent != nil {
				t.Fatal("suppressed resume intent retained", state)
			}
		})
	}
}

func TestContinualIdleResumeAdmissionAcknowledgementLossIsDeduplicated(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	requestedGoal(t, e, id, 20)
	if err := e.ResumeGoalWork(ctx, id); err != nil {
		t.Fatal(err)
	}
	var original goalRuntime
	if err := e.readContinual(ctx, continualKey("goal", id), &original); err != nil {
		t.Fatal(err)
	}
	q, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = q
	defer q.Close()
	if err = e.RecoverContinual(ctx); err != nil {
		t.Fatal(err)
	}
	key := "goal-resume:" + original.GoalID + ":" + original.ResumeIntent.ID
	first, err := q.Enqueue(ctx, id, key, "[host goal-resume] The owner explicitly requested resuming the existing goal. Continue its unfinished work within current budget and step limits; verify achievement before goals.complete. Do not replay prior ambiguous effects. This is a host event carrying the explicit resume request, not a new goal.", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	// Restore only the stale outbox acknowledgement, as if the queue commit won
	// but the final sidecar write was lost. The stable queue key must win.
	if err = e.writeContinual(ctx, continualKey("goal", id), original); err != nil {
		t.Fatal(err)
	}
	if err = e.RecoverContinual(ctx); err != nil {
		t.Fatal(err)
	}
	repeat, err := q.Enqueue(ctx, id, key, "[host goal-resume] The owner explicitly requested resuming the existing goal. Continue its unfinished work within current budget and step limits; verify achievement before goals.complete. Do not replay prior ambiguous effects. This is a host event carrying the explicit resume request, not a new goal.", store.Source{})
	if err != nil || repeat.ID != first.ID {
		t.Fatal(first, repeat, err)
	}
}
