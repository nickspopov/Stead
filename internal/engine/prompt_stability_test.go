package engine

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
)

// The system prompt is one cacheable prefix per run: mid-run goal, harness and
// skill changes reach the model through tool results and the per-step goal
// block, and the next run picks them up in its own pinned prompt.
func TestSystemPromptIsByteStableWithinRunAndRefreshedPerRun(t *testing.T) {
	var systems []string
	var latest []string
	var requests [][]string
	var e *Engine
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		systems = append(systems, r.System)
		latest = append(latest, r.Messages[len(r.Messages)-1].Text)
		var texts []string
		for _, m := range r.Messages {
			texts = append(texts, m.Text)
		}
		requests = append(requests, texts)
		switch len(systems) {
		case 1:
			if _, err := e.Skills.Scaffold("mid-run-skill", "Created during the run", false); err != nil {
				t.Fatal(err)
			}
			return continualTool("change", `import stead
stead.call("goals.create", objective="Stability objective", token_budget=0, user_requested=True)
stead.call("harness.create", entry={"id": "note", "kind": "prompt", "title": "Note", "content": "Mid-run note"})`), nil
		case 2:
			return continualTool("again", "1"), nil
		case 3:
			return continualTool("complete", `stead.call("goals.complete", achieved=True)`), nil
		}
		return provider.Result{Text: "done", Usage: &provider.Usage{Input: 7, Output: 3, TotalTokens: 10}}, nil
	}))
	configureContinualKernel(t, e)
	if _, err := e.Respond(context.Background(), id, "first run"); err != nil {
		t.Fatal(err)
	}
	if len(systems) != 4 || systems[1] != systems[0] || systems[2] != systems[0] || systems[3] != systems[0] {
		t.Fatalf("system prompt changed within one run (%d requests)", len(systems))
	}
	if strings.Contains(systems[0], "Mid-run note") || strings.Contains(systems[0], "mid-run-skill") || strings.Contains(systems[0], "Stability objective") {
		t.Fatal("run-start prompt already contains mid-run changes")
	}
	if !strings.Contains(latest[1], "[host goal-status]") || !strings.Contains(latest[2], "[host goal-status]") || latest[1] == latest[2] || strings.Contains(latest[3], "[host goal-status]") {
		t.Fatalf("per-step goal block missing, static or outliving the goal: %q", latest[1:])
	}
	// Each request extends the previous one byte for byte: blocks already sent stay on their messages.
	for k := 1; k < len(requests); k++ {
		if prev := requests[k-1]; len(requests[k]) <= len(prev) || !slices.Equal(requests[k][:len(prev)], prev) {
			t.Fatalf("request %d does not extend request %d:\n%q\n%q", k+1, k, requests[k], prev)
		}
	}
	if _, err := e.Respond(context.Background(), id, "second run"); err != nil {
		t.Fatal(err)
	}
	for _, text := range requests[4] {
		if strings.Contains(text, "[host goal-status]") {
			t.Fatal("goal blocks from the previous run were re-applied")
		}
	}
	next := systems[len(systems)-1]
	if !strings.Contains(next, "Mid-run note") || !strings.Contains(next, "mid-run-skill") || strings.Contains(next, "Stability objective") {
		t.Fatal("next run did not pin a fresh prompt")
	}
	history, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range history {
		if strings.Contains(m.Text, "[host goal-status]") {
			t.Fatal("transient goal block was stored")
		}
	}
}
