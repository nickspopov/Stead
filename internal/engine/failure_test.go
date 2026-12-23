package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

const upstreamMarker = "UPSTREAM-SECRET-7f3a"

// failureEvents returns the failure events of the newest run of id.
func failureEvents(t *testing.T, ctx context.Context, e *Engine, id string) (store.RunTiming, []store.RunEvent) {
	t.Helper()
	runs, err := e.Store.RecentRuns(ctx, id, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %+v %v", runs, err)
	}
	events, err := e.Store.RunEvents(ctx, runs[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	var failures []store.RunEvent
	for _, event := range events {
		if strings.HasPrefix(event.Detail, store.FailurePrefix) {
			failures = append(failures, event)
		}
	}
	return runs[0], failures
}

func requireOneFailure(t *testing.T, ctx context.Context, e *Engine, id, want string) store.RunTiming {
	t.Helper()
	run, failures := failureEvents(t, ctx, e, id)
	if run.Status != "failed" || len(failures) != 1 {
		t.Fatalf("run %+v failure events %+v", run, failures)
	}
	f := failures[0]
	if f.Kind != "host" || f.Status != "ok" || f.StartedNS != f.FinishedNS || f.Detail != store.FailurePrefix+want || strings.Contains(f.Detail, upstreamMarker) {
		t.Fatalf("failure event %+v, want %s", f, want)
	}
	return run
}

func TestProviderFailureRecordsOneSafeEvent(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("bridge closed")
	fail := true
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		if fail {
			return provider.Result{}, errors.Join(errors.New("provider failed (upstream): "+upstreamMarker), sentinel)
		}
		return provider.Result{Text: "fine"}, nil
	}))
	_, err := e.RespondInput(ctx, id, "input-1", "hello")
	var failure *RunFailure
	if !errors.Is(err, sentinel) || !errors.As(err, &failure) || err.Error() != "provider failed (upstream): "+upstreamMarker+"\nbridge closed" {
		t.Fatalf("error chain or text changed: %v", err)
	}
	run := requireOneFailure(t, ctx, e, id, store.FailureModelProvider)
	if run.ModelCalls != 1 || run.Failed != 1 {
		t.Fatalf("counters changed: %+v", run)
	}
	if note, err := e.FailureNote(ctx, "input-1"); err != nil || note != store.FailureModelProvider {
		t.Fatalf("failure note %q %v", note, err)
	}
	fail = false
	if _, err = e.RespondInput(ctx, id, "input-2", "again"); err != nil {
		t.Fatal(err)
	}
	if run, failures := failureEvents(t, ctx, e, id); run.Status != "completed" || len(failures) != 0 {
		t.Fatalf("successful run %+v recorded %+v", run, failures)
	}
	if note, err := e.FailureNote(ctx, "input-2"); err != nil || note != "" {
		t.Fatalf("successful run note %q %v", note, err)
	}
}

func TestRefusedSignInIsLabelledAndSummarized(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("provider failed (claude_cli_logged_out): " + upstreamMarker)
	}))
	if _, err := e.RespondInput(ctx, id, "input-1", "hello"); err == nil {
		t.Fatal("failure ignored")
	}
	run := requireOneFailure(t, ctx, e, id, store.FailureModelSignIn)
	summaries, err := e.Store.RunSummaries(ctx, id, []string{run.RunID})
	if err != nil || len(summaries) != 1 || summaries[0].Failure != store.FailureModelSignIn || strings.Count(summaries[0].Model, "/") != 1 || strings.Contains(summaries[0].Model, " ") {
		t.Fatalf("summary %+v %v", summaries, err)
	}
}

func TestCancelledRunRecordsNoFailure(t *testing.T) {
	for name, result := range map[string]func(context.Context) error{
		"context error":   func(ctx context.Context) error { return ctx.Err() },
		"unrelated error": func(context.Context) error { return errors.New("stream closed") },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			e, id := reviewEngine(t, reviewProvider(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
				cancel()
				<-ctx.Done()
				return provider.Result{}, result(ctx)
			}))
			_, err := e.Respond(ctx, id, "hello")
			var failure *RunFailure
			if err == nil || errors.As(err, &failure) || (name == "unrelated error") != (err.Error() == "stream closed") {
				t.Fatalf("error %v", err)
			}
			if run, failures := failureEvents(t, context.Background(), e, id); run.Status != "cancelled" || len(failures) != 0 {
				t.Fatalf("run %+v recorded %+v", run, failures)
			}
		})
	}
}

func TestForegroundSummaryTimeoutReportsModelDelay(t *testing.T) {
	ctx := context.Background()
	e := recoveryEngine(t)
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recoveryHistory(t, e, id)
	attempts := 0
	e.Provider = reviewProvider(func(callCtx context.Context, req provider.Request) (provider.Result, error) {
		attempts++
		if req.Purpose != "summary" {
			t.Fatal("expected foreground summary with wait callback")
		}
		provider.ReportModelWait(callCtx, true)
		defer provider.ReportModelWait(callCtx, false)
		run, _ := failureEvents(t, ctx, e, id)
		if !e.ModelDelayed(run.RunID) {
			t.Fatal("missing foreground delay")
		}
		return provider.Result{}, provider.ErrFirstOutputTimeout
	})
	if _, err = e.Respond(ctx, id, "continue"); !errors.Is(err, provider.ErrFirstOutputTimeout) || attempts != 1 {
		t.Fatalf("attempts %d, err %v", attempts, err)
	}
	run := requireOneFailure(t, ctx, e, id, store.FailureModelTimeout)
	if e.ModelDelayed(run.RunID) {
		t.Fatal("delay survived timeout")
	}
}

func TestCompactionFailureRecordsContextSummary(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{}, nil
	}))
	manager, err := contextmanager.New(diagnosticMemory{}, e.Store, func(context.Context, string) (string, error) {
		return "", nil
	}, contextmanager.Config{ContextTokens: 24000, ReservedOutputTokens: 200, SafetyTokens: 100, TailTokens: 6100, SummaryBytes: 300})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	for i := 0; i < 12; i++ {
		if err := e.Store.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("h", 3000)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.requestCompaction(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	_, err = e.Respond(ctx, id, "continue")
	var invalid *contextmanager.CompactionError
	if !errors.As(err, &invalid) {
		t.Fatalf("compaction error lost: %v", err)
	}
	requireOneFailure(t, ctx, e, id, store.FailureContextSummary)
}

func TestCheckpointSaveFailureRecordsStage(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	e.Provider = &lifecycleProvider{codes: map[string]string{
		"flood": "globals()['x' * (5 << 20)] = None",
	}}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "flood"); err == nil {
		t.Fatal("checkpoint failure ignored")
	}
	if run := requireOneFailure(t, ctx, e, id, store.FailureCheckpointSave); run.ToolCalls != 1 || run.Failed != 1 {
		t.Fatalf("counters changed: %+v", run)
	}
}

func TestHostStopRecordsNoFailure(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	e.Config.MaxSteps = 1
	e.Provider = &lifecycleProvider{codes: map[string]string{"cell": "x = 1"}}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.RespondInput(ctx, id, "stop-1", "cell"); err != nil {
		t.Fatal(err)
	}
	run, failures := failureEvents(t, ctx, e, id)
	if note, err := e.HostStopNote(ctx, "stop-1"); err != nil || note == "" || run.Status != "completed" || len(failures) != 0 {
		t.Fatalf("host stop %+v note %q %v failures %+v", run, note, err, failures)
	}
}

type failingMemory struct{}

func (failingMemory) Snapshot(context.Context) (memory.Snapshot, error) {
	return memory.Snapshot{}, errors.New("read " + upstreamMarker)
}

func TestUnclassifiedContextBuildFailureIsHostInternal(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{}, nil
	}))
	manager, err := contextmanager.New(failingMemory{}, e.Store, func(context.Context, string) (string, error) {
		return "", nil
	}, contextmanager.Config{ContextTokens: 24000, ReservedOutputTokens: 200, SafetyTokens: 100, TailTokens: 6100, SummaryBytes: 300})
	if err != nil {
		t.Fatal(err)
	}
	e.Context = manager
	if _, err = e.Respond(ctx, id, "hello"); err == nil || !strings.Contains(err.Error(), upstreamMarker) {
		t.Fatalf("error text changed: %v", err)
	}
	requireOneFailure(t, ctx, e, id, store.FailureHostInternal)
}

func TestFailureLabelsUsePhaseAndTypes(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	<-expired.Done()
	opaque := errors.New(upstreamMarker)
	for _, c := range []struct{ got, want string }{
		{contextFailure(&contextmanager.CompactionError{Kind: "empty"}, store.FailureHostInternal), store.FailureContextSummary},
		{contextFailure(fmt.Errorf("x: %w", &contextmanager.SummaryFailure{Class: upstreamMarker, Err: opaque}), store.FailureHostInternal), store.FailureContextSummary},
		{contextFailure(contextmanager.ErrCompactionStopped, store.FailureHostInternal), store.FailureContextCompaction},
		{contextFailure(fmt.Errorf("x: %w", contextmanager.ErrBudget), store.FailureHostInternal), store.FailureContextCompaction},
		{contextFailure(opaque, store.FailureHostInternal), store.FailureHostInternal},
		{contextFailure(opaque, store.FailureContextCompaction), store.FailureContextCompaction},
		{newRunFailure(context.Background(), store.FailureExecute, opaque).RunFailure(), store.FailureExecute},
		{newRunFailure(context.Background(), "", opaque).RunFailure(), store.FailureHostInternal},
		{newRunFailure(expired, store.FailureModelProvider, opaque).RunFailure(), store.FailureHostTimeout},
	} {
		if c.got != c.want {
			t.Fatalf("got %s, want %s", c.got, c.want)
		}
	}
}

func (m failingMemory) SnapshotAt(ctx context.Context, revision string) (memory.Snapshot, error) {
	return m.Snapshot(ctx)
}

func (m failingMemory) Revision(ctx context.Context) (string, error) {
	snapshot, err := m.Snapshot(ctx)
	return snapshot.Revision, err
}

func TestProviderRefusalRun(t *testing.T) {
	ctx := context.Background()
	script := filepath.Join(t.TempDir(), "refusal.py")
	const reply = `import json
print(json.dumps({"id":json.loads(input())["id"],"ok":False,"error":{"code":"provider_refusal","message":"Provider declined the request (cyber)"}}))`
	if err := os.WriteFile(script, []byte(reply), 0600); err != nil {
		t.Fatal(err)
	}
	e, id := reviewEngine(t, &provider.Bridge{Node: os.Getenv("STEAD_TEST_PYTHON"), Script: script, Env: []string{}})
	_, err := e.RespondInput(ctx, id, "input-1", "hello")
	if !provider.IsRefusal(err) || !strings.Contains(err.Error(), "(cyber)") {
		t.Fatalf("expected a categorized refusal, got %v", err)
	}
	requireOneFailure(t, ctx, e, id, store.FailureModelRefusal)
}
