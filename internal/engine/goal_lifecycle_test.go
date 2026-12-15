package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func goalText(text string) provider.Result {
	return provider.Result{Text: text, Usage: &provider.Usage{Input: 1, Output: 1, TotalTokens: 2}}
}

func continuationCues(t *testing.T, e *Engine, id string) []string {
	t.Helper()
	history, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var cues []string
	for _, m := range history {
		if m.Role == "user" && strings.HasPrefix(m.Text, "[goal continuation") {
			cues = append(cues, m.Text)
		}
	}
	return cues
}

func TestGoalLifecycleUnsettledChildEndsRunAfterOneText(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return goalText("Delegated; waiting for the child report."), nil
	}))
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	if _, err = queue.Spawn(ctx, id, "worker", "Long independent work"); err != nil {
		t.Fatal(err)
	}
	requestedGoal(t, e, id, 0)
	answer, err := e.Respond(ctx, id, "Keep going with the goal")
	if err != nil || answer != "Delegated; waiting for the child report." || calls != 1 {
		t.Fatal(answer, err, calls)
	}
	if cues := continuationCues(t, e, id); len(cues) != 0 {
		t.Fatal(cues)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal("waiting on a child must not suspend the goal", yes, err)
	}
}

// A reflector child never wakes its parent, so it does not defer the goal.
func TestGoalLifecycleReflectorChildDoesNotDeferGoal(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return goalText("Still working."), nil
	}))
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	child, err := queue.Spawn(ctx, id, "reflection-held", "Held reflection")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.writeContinual(ctx, reflectionChildKey+child.ID, reflectionRun{ID: "held", Conversation: id, Child: child.ID, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	requestedGoal(t, e, id, 0)
	if _, err = e.Respond(ctx, id, "Keep going with the goal"); err != nil || calls != 1+goalTextContinuationLimit {
		t.Fatal(err, calls)
	}
	if cues := continuationCues(t, e, id); len(cues) != goalTextContinuationLimit {
		t.Fatal(cues)
	}
}

func TestGoalLifecycleRunningProcessEndsRunAfterOneText(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return goalText("Build started; waiting for it."), nil
	}))
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shells.Close() })
	e.Processes = shells
	if _, err = shells.Start(ctx, id, "sleep 30", processes.Options{}); err != nil {
		t.Fatal(err)
	}
	requestedGoal(t, e, id, 0)
	if answer, err := e.Respond(ctx, id, "Keep going"); err != nil || answer != "Build started; waiting for it." || calls != 1 {
		t.Fatal(answer, err, calls)
	}
}

func TestGoalLifecycleContinuationCueAndLimit(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls > 1 {
			last := r.Messages[len(r.Messages)-1]
			want := "[goal continuation " + string(rune('0'+calls-1)) + "/3]"
			if last.Role != "user" || !strings.HasPrefix(last.Text, want) || !strings.Contains(last.Text, "Finish the explicitly requested task") {
				t.Fatalf("call %d lacks explicit continuation cue: %+v", calls, last)
			}
		}
		return goalText("Okay."), nil
	}))
	requestedGoal(t, e, id, 0)
	answer, err := e.RespondInput(ctx, id, "input:pause", "Work on the goal")
	if err != nil || calls != 1+goalTextContinuationLimit {
		t.Fatal(answer, err, calls)
	}
	if !strings.HasPrefix(answer, "Okay.\n\n") || !strings.Contains(answer, goalContinuationLimitNote) {
		t.Fatal(answer)
	}
	if note, err := e.HostStopNote(ctx, "input:pause"); err != nil || note != goalContinuationLimitNote {
		t.Fatalf("goal pause stop note %q %v", note, err)
	}
	if cues := continuationCues(t, e, id); len(cues) != goalTextContinuationLimit {
		t.Fatal(cues)
	}
	if yes, _, err := e.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal("continuation limit must not suspend the goal", yes, err)
	}
}

func TestGoalLifecycleToolUseResetsContinuationLimit(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		if calls == 4 {
			return continualTool("work", `print("progress")`), nil
		}
		return goalText("Thinking about it."), nil
	}))
	configureContinualKernel(t, e)
	e.Config.MaxSteps = 20
	requestedGoal(t, e, id, 0)
	answer, err := e.Respond(ctx, id, "Work on the goal")
	if err != nil || calls != 8 || !strings.Contains(answer, goalContinuationLimitNote) {
		t.Fatal(answer, err, calls)
	}
}

func TestGoalLifecycleStepCapCompletesWithLastText(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		result := continualTool("step"+string(rune('0'+calls)), `print("step")`)
		result.Text = "Halfway: parsed 3 of 5 files."
		return result, nil
	}))
	configureContinualKernel(t, e)
	e.Config.MaxSteps = 2
	requestedGoal(t, e, id, 0)
	answer, err := e.RespondInput(ctx, id, "input:cap", "Do the long task")
	if err != nil || calls != 2 {
		t.Fatal(answer, err, calls)
	}
	if !strings.HasPrefix(answer, "Halfway: parsed 3 of 5 files.\n\n[host] Run stopped at the 2 model step limit") || !strings.Contains(answer, "goal's autonomous continuation is suspended") {
		t.Fatal(answer)
	}
	if receipt, known, err := e.CompletedResponse(ctx, "input:cap"); err != nil || !known || receipt != answer {
		t.Fatal("capped run not completed with delivered text", receipt, known, err)
	}
	if note, err := e.HostStopNote(ctx, "input:cap"); err != nil || "Halfway: parsed 3 of 5 files.\n\n"+note != answer {
		t.Fatalf("step-limit stop note %q %v", note, err)
	}
	if yes, reason, err := e.GoalContinuation(ctx, id); err != nil || yes || reason != "model step limit reached" {
		t.Fatal(yes, reason, err)
	}
}

func TestGoalLifecycleStepCapWithoutGoalOmitsSuspension(t *testing.T) {
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		result := continualTool("step"+string(rune('0'+calls)), `print("step")`)
		result.Text = "Still working."
		return result, nil
	}))
	configureContinualKernel(t, e)
	e.Config.MaxSteps = 2
	answer, err := e.Respond(context.Background(), id, "Do the long task")
	if err != nil || !strings.HasPrefix(answer, "Still working.\n\n[host] Run stopped at the 2 model step limit") || strings.Contains(answer, "goal") {
		t.Fatal(answer, err)
	}
}

func TestGoalLifecyclePendingInputEndsRunAfterOneText(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return goalText("Noted."), nil
	}))
	queue, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: e, Workers: 1, PollInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { queue.Close() })
	e.Tasks = queue
	if _, err = queue.Enqueue(ctx, id, "completion:child-1", "Subagent worker completed: report ready", store.Source{}); err != nil {
		t.Fatal(err)
	}
	requestedGoal(t, e, id, 0)
	if answer, err := e.Respond(ctx, id, "Keep going"); err != nil || answer != "Noted." || calls != 1 {
		t.Fatal(answer, err, calls)
	}
	if cues := continuationCues(t, e, id); len(cues) != 0 {
		t.Fatal(cues)
	}
}
