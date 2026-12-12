package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type timedProvider struct{ calls int }

func (p *timedProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	p.calls++
	switch p.calls {
	case 1:
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell1", Name: "python_repl", Arguments: json.RawMessage(`{"code":"print(1)"}`)}}}, nil
	case 2:
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell2", Name: "python_repl", Arguments: json.RawMessage(`{"code":"1/0"}`)}}}, nil
	case 3:
		return provider.Result{Text: "done", ServedModel: "fallback"}, nil
	}
	return provider.Result{}, errors.New("provider unavailable")
}

func TestRunRecordsModelAndToolTimings(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: &timedProvider{}, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "fast"}}
	defer e.Close()
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "work"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "again"); err == nil {
		t.Fatal("provider failure ignored")
	}
	runs, err := db.RecentRuns(ctx, id, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs %+v %v", runs, err)
	}
	failed, completed := runs[0], runs[1]
	if completed.Status != "completed" || completed.ModelCalls != 3 || completed.ToolCalls != 2 || completed.Failed != 1 {
		t.Fatalf("completed run %+v", completed)
	}
	if completed.StartedNS == 0 || completed.FinishedNS < completed.StartedNS+completed.ModelNS+completed.ToolNS || completed.ToolNS <= 0 {
		t.Fatalf("inconsistent timing %+v", completed)
	}
	all, err := db.RunEvents(ctx, completed.RunID)
	if err != nil {
		t.Fatal(err)
	}
	// Host phases (prompt, compaction-check, context-build) are recorded per step
	// and excluded here; the model/tool sequence is checked exactly.
	hostPhases := 0
	events := all[:0]
	for _, event := range all {
		if event.Kind == "host" {
			hostPhases++
			continue
		}
		events = append(events, event)
	}
	if len(events) != 5 || hostPhases < 6 {
		t.Fatalf("events %+v (host phases %d) %v", all, hostPhases, err)
	}
	// The second cell raises ZeroDivisionError: a Python error is a failed tool call.
	want := []struct{ kind, detail, status string }{{"model", "test/fast", "ok"}, {"tool", "python_repl kernel-start", "ok"}, {"model", "test/fast", "ok"}, {"tool", "python_repl", "error"}, {"model", "test/fast→fallback", "ok"}}
	for i, event := range events {
		if event.Kind != want[i].kind || event.Detail != want[i].detail || event.Status != want[i].status || event.ConversationID != id || event.FinishedNS < event.StartedNS {
			t.Fatalf("event %d: %+v", i, event)
		}
	}
	if failed.Status != "failed" || failed.ModelCalls != 1 || failed.Failed != 1 || failed.ToolCalls != 0 {
		t.Fatalf("failed run %+v", failed)
	}
	all, err = db.RunEvents(ctx, failed.RunID)
	if err != nil {
		t.Fatal(err)
	}
	modelEvents := 0
	for _, event := range all {
		if event.Kind == "model" {
			modelEvents++
			if event.Status != "error" || !strings.Contains(event.Detail, " error: ") {
				t.Fatalf("failed call not recorded: %+v", event)
			}
		}
	}
	if modelEvents != 1 {
		t.Fatalf("failed call not recorded: %+v", all)
	}
}

func TestCheckpointFailureNamesStage(t *testing.T) {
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
	runs, err := e.Store.RecentRuns(ctx, id, 1)
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" || runs[0].ToolCalls != 1 || runs[0].Failed != 1 {
		t.Fatalf("runs %+v %v", runs, err)
	}
	events, err := e.Store.RunEvents(ctx, runs[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	for _, event := range events {
		if event.Kind == "tool" {
			tools = append(tools, event.Status+" "+event.Detail)
		}
	}
	if len(tools) != 1 || tools[0] != "error python_repl kernel-start checkpoint-save" {
		t.Fatalf("tool events %q", tools)
	}
}
