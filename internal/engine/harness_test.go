package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

type harnessTestProvider func(context.Context, provider.Request) (provider.Result, error)

func (f harnessTestProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	return f(ctx, r)
}
func harnessTestEngine(t *testing.T, p provider.Client) (*Engine, string, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "harness.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	manager, err := skills.New(skills.Config{AgentHome: filepath.Join(t.TempDir(), "agent")})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Skills: manager, Provider: p, Config: Config{Provider: "default-provider", Model: "default-model", Thinking: "low"}}
	if err = e.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(); db.Close() })
	first, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, first, second
}
func harnessCall(t *testing.T, e *Engine, id, method string, args any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.harnessCapability(context.Background(), id, method, raw)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return result
}
func TestHarnessCapabilitiesScopedCRUDAndGoalLifecycle(t *testing.T) {
	e, a, b := harnessTestEngine(t, nil)
	raw := harnessCall(t, e, a, "harness.create", map[string]any{"entry": harness.Entry{ID: "same", Kind: harness.Prompt, Title: "Local", Content: "A secret"}})
	var entry harness.Entry
	if err := json.Unmarshal(raw, &entry); err != nil || entry.Version != 1 {
		t.Fatalf("create %s %v", raw, err)
	}
	harnessCall(t, e, b, "harness.create", map[string]any{"entry": harness.Entry{ID: "same", Kind: harness.Prompt, Title: "Other", Content: "B secret"}})
	harnessCall(t, e, a, "harness.create", map[string]any{"global": true, "entry": harness.Entry{ID: "shared", Kind: harness.Prompt, Title: "Shared", Content: "Shared instruction"}})
	snapshot, err := e.Harness.PromptSnapshot(context.Background(), a)
	if err != nil || !strings.Contains(snapshot.Text, "A secret") || !strings.Contains(snapshot.Text, "Shared instruction") || strings.Contains(snapshot.Text, "B secret") {
		t.Fatalf("scope %s %v", snapshot.Text, err)
	}
	if raw = harnessCall(t, e, a, "harness.search", map[string]any{"query": "secret", "kind": "prompt"}); !strings.Contains(string(raw), "A secret") || strings.Contains(string(raw), "B secret") {
		t.Fatal(string(raw))
	}
	entry.Content = "A updated"
	harnessCall(t, e, a, "harness.update", map[string]any{"entry": entry, "expected_version": 1})
	raw, _ = json.Marshal(map[string]any{"entry": entry, "expected_version": 1})
	if _, err = e.harnessCapability(context.Background(), a, "harness.update", raw); !errors.Is(err, harness.ErrConflict) {
		t.Fatal(err)
	}
	if string(harnessCall(t, e, a, "goals.get", map[string]any{})) != "null" {
		t.Fatal("implicit goal")
	}
	raw = json.RawMessage(`{"objective":"work","user_requested":false}`)
	if _, err = e.harnessCapability(context.Background(), a, "goals.create", raw); err == nil {
		t.Fatal("unrequested goal accepted")
	}
	harnessCall(t, e, a, "goals.create", map[string]any{"objective": "explicit requested work", "token_budget": 200, "user_requested": true})
	if raw = harnessCall(t, e, b, "goals.get", map[string]any{}); string(raw) != "null" {
		t.Fatal("goal leaked")
	}
	harnessCall(t, e, a, "goals.complete", map[string]any{"achieved": true})
	raw = json.RawMessage(`{"sessionID":"` + b + `"}`)
	if _, err = e.harnessCapability(context.Background(), a, "harness.list", raw); err == nil {
		t.Fatal("session override accepted")
	}
	raw = json.RawMessage(`{"global":true}`)
	if _, err = e.harnessCapability(context.Background(), a, "goals.get", raw); err == nil {
		t.Fatal("global goal accepted")
	}
	harnessCall(t, e, a, "harness.delete", map[string]any{"id": "same", "expected_version": 2})
}
func TestHarnessInstalledSkillValidationAndMalformedArgs(t *testing.T) {
	e, a, _ := harnessTestEngine(t, nil)
	if _, err := e.harnessCapability(context.Background(), a, "harness.create", json.RawMessage(`{"entry":{"id":"missing","kind":"skill","title":"Missing","skillReference":"missing"}}`)); err == nil {
		t.Fatal("missing skill accepted")
	}
	if _, err := e.Skills.Create("installed", "---\nname: installed\ndescription: test\n---\n# Test\n"); err != nil {
		t.Fatal(err)
	}
	harnessCall(t, e, a, "harness.create", map[string]any{"entry": harness.Entry{ID: "reference", Kind: harness.Skill, Title: "Installed", SkillReference: "installed"}})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.harnessCapability(canceled, a, "harness.list", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, raw := range []string{`null`, `{} {}`, `{"global":"true"}`, `{"entry":{"id":"x","kind":"prompt","title":"X","content":"X","permissions":true}}`} {
		if _, err := e.harnessCapability(context.Background(), a, "harness.list", json.RawMessage(raw)); err == nil {
			t.Fatalf("malformed args accepted %s", raw)
		}
	}
}

func TestHarnessAdapterRejectsCamelCase(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	for _, raw := range []string{`{"objective":"work","userRequested":true}`, `{"objective":"work","tokenBudget":50,"user_requested":true}`, `{"id":"missing","expectedVersion":1}`} {
		method := "goals.create"
		if strings.Contains(raw, "expectedVersion") {
			method = "harness.delete"
		}
		if _, err := e.harnessCapability(ctx, id, method, json.RawMessage(raw)); err == nil {
			t.Fatalf("legacy camelCase accepted %s", raw)
		}
	}
}

func TestHarnessGoalPauseResumeClearPersistsAndCannotBypassBudget(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, nil)
	harnessCall(t, e, id, "goals.create", map[string]any{"objective": "explicit requested goal", "token_budget": 10, "user_requested": true})
	for _, method := range []string{"goals.pause", "goals.resume", "goals.clear"} {
		if _, err := e.harnessCapability(ctx, id, method, json.RawMessage(`{}`)); err == nil {
			t.Fatalf("unrequested lifecycle accepted %s", method)
		}
	}
	harnessCall(t, e, id, "goals.pause", map[string]any{"user_requested": true})
	restarted := &Engine{Store: e.Store, Harness: e.Harness}
	if yes, reason, err := restarted.GoalContinuation(ctx, id); err != nil || yes || reason != "paused by owner" {
		t.Fatalf("pause restart %v %s %v", yes, reason, err)
	}
	harnessCall(t, restarted, id, "goals.resume", map[string]any{"user_requested": true})
	if yes, _, err := restarted.GoalContinuation(ctx, id); err != nil || !yes {
		t.Fatal(yes, err)
	}
	goalID, err := restarted.GoalUsageTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = restarted.AccountGoalUsage(ctx, id, goalID, nil); err != nil {
		t.Fatal(err)
	}
	harnessCall(t, restarted, id, "goals.pause", map[string]any{"user_requested": true})
	harnessCall(t, restarted, id, "goals.resume", map[string]any{"user_requested": true})
	if _, err = restarted.GoalUsageTarget(ctx, id); !errors.Is(err, ErrGoalBudget) {
		t.Fatal("resume bypassed unknown budget", err)
	}
	raw := harnessCall(t, restarted, id, "goals.clear", map[string]any{"user_requested": true})
	var cancelled harness.Goal
	if err = json.Unmarshal(raw, &cancelled); err != nil || cancelled.Status != "cancelled" || cancelled.CompletedAt != nil || cancelled.CancelledAt == nil {
		t.Fatalf("clear false achievement %s %v", raw, err)
	}
	if _, err = restarted.harnessCapability(ctx, id, "goals.resume", json.RawMessage(`{"user_requested":true}`)); !errors.Is(err, harness.ErrConflict) {
		t.Fatal("cancelled revived", err)
	}
	if yes, _, err := restarted.GoalContinuation(ctx, id); err != nil || yes {
		t.Fatal("cancelled continued", yes, err)
	}
	for _, method := range []string{"goals.pause", "goals.resume", "goals.clear"} {
		if _, ok := capabilityCatalog[method]; !ok {
			t.Fatal("missing lifecycle catalog", method)
		}
	}
}
