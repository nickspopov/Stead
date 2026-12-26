package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestOwnerInstructionsPromptPlacementAndEmptyIdentity(t *testing.T) {
	ctx := context.Background()
	var reqs []provider.Request
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		reqs = append(reqs, r)
		return provider.Result{Text: "ok", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
	}))
	e.Config.System = "HOUSE ROOT TEXT"
	e.Config.ChildSystem = "HOUSE CHILD TEXT"
	e.Config.ResidentSystem = "HOUSE RESIDENT TEXT"

	// Baseline with no record stored.
	emptyPrompt, err := e.basePrompt(ctx, id, e.Config)
	if err != nil {
		t.Fatalf("empty basePrompt: %v", err)
	}
	if strings.Contains(emptyPrompt, ownerInstructionsHeading) {
		t.Fatalf("empty prompt should not contain owner heading")
	}

	// Explicitly saving empty text yields the exact same bytes.
	saved, err := e.SetOwnerInstructions(ctx, 0, "")
	if err != nil {
		t.Fatalf("save empty: %v", err)
	}
	emptySavedPrompt, err := e.basePrompt(ctx, id, e.Config)
	if err != nil {
		t.Fatalf("empty saved basePrompt: %v", err)
	}
	if emptySavedPrompt != emptyPrompt {
		t.Fatalf("empty saved prompt differs from baseline")
	}

	// Non-empty owner instructions appear directly after house text and before runtime facts.
	const rules = "Write in plain English, outcome first."
	if _, err := e.SetOwnerInstructions(ctx, saved.Revision, rules); err != nil {
		t.Fatalf("save rules: %v", err)
	}
	if _, err := e.Respond(ctx, id, "hello"); err != nil {
		t.Fatalf("root respond: %v", err)
	}
	if len(reqs) != 1 {
		t.Fatalf("expected 1 request, got %d", len(reqs))
	}
	got := reqs[0].System
	wantPrefix := "HOUSE ROOT TEXT\n\n# Instructions from the owner\n" + rules + "\n\n" + runtimePrompt(e.Config)
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("root prompt prefix mismatch:\ngot:  %q\nwant: %q", got[:min(len(got), len(wantPrefix)+40)], wantPrefix)
	}

	// Resident prompt: after house text and BEFORE # Resident prompt.
	resSettings := store.DefaultResidentSettings()
	resSettings.Prompt = "Resident specific rules."
	resPrompt, err := e.residentPrompt(ctx, id, e.Config, resSettings)
	if err != nil {
		t.Fatalf("residentPrompt: %v", err)
	}
	wantResPrefix := "HOUSE RESIDENT TEXT\n\n# Instructions from the owner\n" + rules + "\n\n# Resident prompt\nResident specific rules."
	if !strings.HasPrefix(resPrompt, wantResPrefix) {
		t.Fatalf("resident prompt prefix mismatch:\ngot:  %q\nwant: %q", resPrompt[:min(len(resPrompt), len(wantResPrefix)+40)], wantResPrefix)
	}

	// Voice instructions do NOT include owner instructions.
	voice := e.ResidentVoiceInstructions("Speak warmly.")
	if strings.Contains(voice, ownerInstructionsHeading) || strings.Contains(voice, rules) {
		t.Fatalf("voice instructions must not include owner instructions: %q", voice)
	}
}

func TestOwnerInstructionsHierarchyAndExclusions(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Init(ctx); err != nil {
		t.Fatal(err)
	}

	var summaryReq *provider.Request
	e := &Engine{
		Store:         s,
		Memory:        mem,
		ResolveModel:  func(_ context.Context, _ string) (string, string, error) { return "test", "test-model", nil },
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Provider: harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
			if r.Purpose == "summary" {
				cp := r
				summaryReq = &cp
				return provider.Result{Text: "summary text", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
			}
			return provider.Result{Text: "ok", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
		}),
		Config: Config{
			Provider:          "test",
			Model:             "test-model",
			System:            "HOUSE ROOT\n\nMEM SECTION",
			ChildSystem:       "HOUSE CHILD\n\nMEM SECTION",
			MemoryPrompt:      "MEM SECTION",
			MaxSteps:          4,
			ContextTailTokens: 100,
		},
	}
	ts, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, Workers: 1, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ts.Close() })
	e.Tasks = ts
	if err := e.ConfigureContext(); err != nil {
		t.Fatalf("ConfigureContext: %v", err)
	}

	const rules = "Always cite exit codes."
	if _, err := e.SetOwnerInstructions(ctx, 0, rules); err != nil {
		t.Fatalf("set owner instructions: %v", err)
	}

	rootID, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Child with memory "none".
	childNone, err := ts.SpawnWithOptions(ctx, rootID, "worker", "do work", tasks.AgentOptions{Memory: "none"})
	if err != nil {
		t.Fatal(err)
	}
	childPrompt, err := e.basePrompt(ctx, childNone.ID, e.Config)
	if err != nil {
		t.Fatalf("child basePrompt: %v", err)
	}
	if strings.Contains(childPrompt, "MEM SECTION") {
		t.Fatalf("memory none child should omit MEM SECTION")
	}
	if !strings.HasPrefix(childPrompt, "HOUSE CHILD\n\n# Instructions from the owner\n"+rules+"\n\n"+runtimePrompt(e.Config)) {
		t.Fatalf("memory none child missing owner instructions: %q", childPrompt[:min(len(childPrompt), 200)])
	}

	// Grandchild (depth 2).
	grandchild, err := ts.Spawn(ctx, childNone.ID, "subworker", "sub work")
	if err != nil {
		t.Fatal(err)
	}
	grandPrompt, err := e.basePrompt(ctx, grandchild.ID, e.Config)
	if err != nil {
		t.Fatalf("grandchild basePrompt: %v", err)
	}
	if !strings.Contains(grandPrompt, "# Instructions from the owner\n"+rules) {
		t.Fatalf("grandchild missing owner instructions")
	}

	// Reflector child does NOT get owner instructions.
	reflChild, err := ts.Spawn(ctx, rootID, "reflector", "reflect")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.recordReflector(ctx, reflectionRun{ID: "refl-1", Conversation: rootID, Child: reflChild.ID, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	reflPrompt, err := e.basePrompt(ctx, reflChild.ID, e.Config)
	if err != nil {
		t.Fatalf("reflector basePrompt: %v", err)
	}
	if strings.Contains(reflPrompt, ownerInstructionsHeading) || strings.Contains(reflPrompt, rules) {
		t.Fatalf("reflector child must NOT include owner instructions")
	}

	// Summarizer does NOT get owner instructions.
	for i := 0; i < 6; i++ {
		if err := s.Append(ctx, rootID, store.Message{Role: "user", Text: strings.Repeat("message content ", 20)}); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(ctx, rootID, store.Message{Role: "assistant", Text: strings.Repeat("reply content ", 20)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.RequestCompaction(ctx, rootID, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.CompactPending(ctx, rootID); err != nil {
		t.Fatalf("CompactPending: %v", err)
	}
	if summaryReq == nil {
		t.Fatalf("expected summary request")
	}
	if strings.Contains(summaryReq.System, ownerInstructionsHeading) || strings.Contains(summaryReq.System, rules) {
		t.Fatalf("summarizer must NOT include owner instructions: %q", summaryReq.System)
	}
}

func TestOwnerInstructionsMidRunPinAndUnreadableFailure(t *testing.T) {
	ctx := context.Background()
	var systems []string
	var e *Engine
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		systems = append(systems, r.System)
		if len(systems) == 1 {
			if _, err := e.SetOwnerInstructions(ctx, 1, "Second rules."); err != nil {
				t.Errorf("mid-run save: %v", err)
			}
			return continualTool("step1", "1+1"), nil
		}
		return provider.Result{Text: "done", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
	}))
	configureContinualKernel(t, e)
	if _, err := e.SetOwnerInstructions(ctx, 0, "First rules."); err != nil {
		t.Fatal(err)
	}

	if _, err := e.Respond(ctx, id, "run 1"); err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if len(systems) != 2 {
		t.Fatalf("expected 2 requests in run 1, got %d", len(systems))
	}
	if systems[0] != systems[1] {
		t.Fatalf("mid-run change altered system prompt within the same run")
	}
	if !strings.Contains(systems[0], "First rules.") || strings.Contains(systems[0], "Second rules.") {
		t.Fatalf("run 1 did not pin first rules")
	}

	if _, err := e.Respond(ctx, id, "run 2"); err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if len(systems) != 3 {
		t.Fatalf("expected 3 total requests, got %d", len(systems))
	}
	if !strings.Contains(systems[2], "Second rules.") || strings.Contains(systems[2], "First rules.") {
		t.Fatalf("run 2 did not pick up updated rules")
	}

	// Corrupt owner/instructions record fails the run with FailureHostInstructions and makes no model call.
	if err := e.Store.PutState(ctx, store.OwnerInstructionsKey, json.RawMessage(`{"text":"x","revision":1,"bad":true}`)); err != nil {
		t.Fatal(err)
	}
	_, err := e.Respond(ctx, id, "run 3")
	if err == nil {
		t.Fatalf("expected failure on unreadable owner instructions")
	}
	var rf *RunFailure
	if !errors.As(err, &rf) || rf.RunFailure() != store.FailureHostInstructions {
		t.Fatalf("expected FailureHostInstructions, got %T %v", err, err)
	}
	if len(systems) != 3 {
		t.Fatalf("provider should not have been called when owner instructions are unreadable")
	}
}
