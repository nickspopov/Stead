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

func strPtr(s string) *string { return &s }

func TestOwnerInstructionsActualRequestsRootChildGrandchildReflectorSummarizer(t *testing.T) {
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

	var byConv = map[string][]provider.Request{}
	var summaryReqs []provider.Request
	e := &Engine{
		Store:        s,
		Memory:       mem,
		ResolveModel: func(_ context.Context, _ string) (string, string, error) { return "test", "test-model", nil },
		ValidateModel: func(context.Context, string, string, string) error {
			return nil
		},
		Provider: harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
			if r.Purpose == "summary" {
				summaryReqs = append(summaryReqs, r)
				return provider.Result{Text: "summary text", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
			}
			byConv[r.Conversation] = append(byConv[r.Conversation], r)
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

	rootID, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Empty baseline matches legacy prefix without owner section.
	if _, err := e.Respond(ctx, rootID, "empty baseline"); err != nil {
		t.Fatalf("empty root respond: %v", err)
	}
	legacyPrefix := "HOUSE ROOT\n\nMEM SECTION\n\n" + runtimePrompt(e.Config)
	if !strings.HasPrefix(byConv[rootID][0].System, legacyPrefix) || strings.Contains(byConv[rootID][0].System, ownerInstructionsHeading) {
		t.Fatalf("empty baseline mismatch: %q", byConv[rootID][0].System[:min(len(byConv[rootID][0].System), 180)])
	}

	// Save rules and verify ACTUAL requests of root, child(memory=none), grandchild, reflector, summarizer.
	const rules = "UNIQUE-OWNER-RULES-99"
	if _, err := e.SetOwnerInstructions(ctx, strPtr(""), rules); err != nil {
		t.Fatalf("set owner instructions: %v", err)
	}

	// Root request.
	if _, err := e.Respond(ctx, rootID, "root with rules"); err != nil {
		t.Fatalf("root respond: %v", err)
	}
	rootSys := byConv[rootID][1].System
	wantRootPrefix := "HOUSE ROOT\n\nMEM SECTION\n\n# Instructions from the owner\n" + rules + "\n\n" + runtimePrompt(e.Config)
	if !strings.HasPrefix(rootSys, wantRootPrefix) {
		t.Fatalf("root request prefix mismatch:\ngot:  %q\nwant: %q", rootSys[:min(len(rootSys), len(wantRootPrefix)+20)], wantRootPrefix)
	}

	// Child with memory "none".
	childNone, err := ts.SpawnWithOptions(ctx, rootID, "worker", "do work", tasks.AgentOptions{Memory: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, childNone.ID, "child run"); err != nil {
		t.Fatalf("child respond: %v", err)
	}
	childSys := byConv[childNone.ID][0].System
	if strings.Contains(childSys, "MEM SECTION") {
		t.Fatalf("memory none child should omit MEM SECTION")
	}
	wantChildPrefix := "HOUSE CHILD\n\n# Instructions from the owner\n" + rules + "\n\n" + runtimePrompt(e.Config)
	if !strings.HasPrefix(childSys, wantChildPrefix) {
		t.Fatalf("child request prefix mismatch: %q", childSys[:min(len(childSys), 200)])
	}

	// Grandchild (depth 2).
	grandchild, err := ts.Spawn(ctx, childNone.ID, "subworker", "sub work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, grandchild.ID, "grandchild run"); err != nil {
		t.Fatalf("grandchild respond: %v", err)
	}
	if !strings.Contains(byConv[grandchild.ID][0].System, "# Instructions from the owner\n"+rules) {
		t.Fatalf("grandchild request missing owner instructions")
	}

	// Reflector child: actual request must NOT contain owner instructions.
	reflChild, err := ts.Spawn(ctx, rootID, "reflector", "reflect")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.recordReflector(ctx, reflectionRun{ID: "refl-1", Conversation: rootID, Child: reflChild.ID, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, reflChild.ID, "reflect now"); err != nil {
		t.Fatalf("reflector respond: %v", err)
	}
	for _, r := range byConv[reflChild.ID] {
		if strings.Contains(r.System, ownerInstructionsHeading) || strings.Contains(r.System, rules) {
			t.Fatalf("reflector system must NOT contain owner instructions")
		}
		for _, m := range r.Messages {
			if strings.Contains(m.Text, ownerInstructionsHeading) || strings.Contains(m.Text, rules) {
				t.Fatalf("reflector message must NOT contain owner instructions")
			}
		}
	}

	// Summarizer: actual request must NOT contain owner instructions.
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
	if len(summaryReqs) == 0 {
		t.Fatalf("expected summary request")
	}
	for _, r := range summaryReqs {
		if strings.Contains(r.System, ownerInstructionsHeading) || strings.Contains(r.System, rules) {
			t.Fatalf("summarizer system must NOT contain owner instructions: %q", r.System)
		}
		for _, m := range r.Messages {
			if strings.Contains(m.Text, ownerInstructionsHeading) || strings.Contains(m.Text, rules) {
				t.Fatalf("summarizer message must NOT contain owner instructions")
			}
		}
	}

	// Voice instructions do NOT contain owner instructions.
	voice := e.ResidentVoiceInstructions("Speak warmly.")
	if strings.Contains(voice, ownerInstructionsHeading) || strings.Contains(voice, rules) {
		t.Fatalf("voice instructions must NOT contain owner instructions: %q", voice)
	}
}

func TestOwnerInstructionsResidentLiveVsFoldAndMergeAuthors(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var liveReqs, authorReqs []provider.Request
	overflow := true
	e := &Engine{
		Store:  db,
		Memory: compactionMemory(t),
		Config: Config{
			Provider:       "anthropic",
			Model:          "model-a",
			ResidentSystem: "HOUSE RESIDENT",
		},
		Models:        []provider.Model{{Provider: "anthropic", ID: "model-a", ContextWindow: 40000, Input: []string{"text"}}},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Provider: reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
			if r.Purpose == "summary" {
				authorReqs = append(authorReqs, r)
				if len(r.Messages) > 0 && strings.Contains(r.Messages[0].Text, "<<<FOLDS") {
					return provider.Result{Text: "I merged the earlier milestone folds."}, nil
				}
				return provider.Result{Text: strings.Repeat("I recorded the milestone details. ", 20)}, nil
			}
			liveReqs = append(liveReqs, r)
			if overflow {
				overflow = false
				return provider.Result{}, errOverflow
			}
			return provider.Result{Text: "answered"}, nil
		}),
	}
	t.Cleanup(func() { _ = e.Close() })
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}

	const ownerRule = "OWNER-RULE-NEVER-IN-AUTHORS"
	const residentRule = "RESIDENT-PROMPT-MARKER"
	if _, err := e.SetOwnerInstructions(ctx, strPtr(""), ownerRule); err != nil {
		t.Fatal(err)
	}

	settings := store.DefaultResidentSettings()
	settings.Prompt = residentRule
	settings.BudgetTokens = 5800
	settings.TailTokens = 1000
	settings.SegmentTokens = 1000
	settings.FoldTokens = 400
	settings.FoldTargetTokens = 200
	settings.MergeFanIn = 2

	id := "resident-owner-test"
	if err := db.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	// Seed enough history to trigger multiple L1 folds and an L2 merge.
	for i := 0; i < 40; i++ {
		if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("owner topic details ", 15)}); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, id, store.Message{Role: "assistant", Text: strings.Repeat("assistant response notes ", 15)}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := e.Respond(ctx, id, "final question"); err != nil {
		t.Fatalf("resident respond: %v", err)
	}
	if len(liveReqs) < 2 {
		t.Fatalf("expected overflow retry (>=2 live requests), got %d", len(liveReqs))
	}
	for i, r := range liveReqs {
		if !strings.Contains(r.System, "# Instructions from the owner\n"+ownerRule) {
			t.Fatalf("live request %d missing owner instructions", i)
		}
		if strings.Index(r.System, ownerRule) >= strings.Index(r.System, residentRule) {
			t.Fatalf("live request %d: owner instructions must appear before Resident prompt", i)
		}
	}
	if len(authorReqs) < 2 {
		t.Fatalf("expected fold and merge author requests (>=2), got %d", len(authorReqs))
	}
	var sawMerge bool
	for i, r := range authorReqs {
		if strings.Contains(r.System, ownerInstructionsHeading) || strings.Contains(r.System, ownerRule) {
			t.Fatalf("author request %d leaked owner instructions into fold/merge system prompt", i)
		}
		for _, m := range r.Messages {
			if strings.Contains(m.Text, ownerInstructionsHeading) || strings.Contains(m.Text, ownerRule) {
				t.Fatalf("author request %d leaked owner instructions into message body", i)
			}
		}
		if !strings.Contains(r.System, residentRule) {
			t.Fatalf("author request %d missing Resident prompt", i)
		}
		if len(r.Messages) > 0 && strings.Contains(r.Messages[0].Text, "<<<FOLDS") {
			sawMerge = true
		}
	}
	if !sawMerge {
		t.Fatalf("expected at least one merge author request (with <<<FOLDS) in %d author calls", len(authorReqs))
	}

	// Background fold preparation also excludes owner instructions.
	for i := 0; i < 6; i++ {
		if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("more background text ", 18)}); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, id, store.Message{Role: "assistant", Text: strings.Repeat("more background reply ", 18)}); err != nil {
			t.Fatal(err)
		}
	}
	beforePrep := len(authorReqs)
	calls, err := e.prepareFolds(ctx, id, 1, e.Config)
	if err != nil {
		t.Fatalf("prepareFolds: %v", err)
	}
	if calls == 0 || len(authorReqs) <= beforePrep {
		t.Fatalf("expected background prepareFolds to issue at least 1 author call (calls=%d)", calls)
	}
	for i := beforePrep; i < len(authorReqs); i++ {
		if strings.Contains(authorReqs[i].System, ownerInstructionsHeading) || strings.Contains(authorReqs[i].System, ownerRule) {
			t.Fatalf("background fold author request %d leaked owner instructions", i)
		}
	}
}

func TestOwnerInstructionsMidRunPinInspectAndUnreadableFailure(t *testing.T) {
	ctx := context.Background()
	var reqs []provider.Request
	var e *Engine
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		reqs = append(reqs, r)
		if len(reqs) == 1 {
			// Damage the record mid-run: step 2 AND in-run context.inspect must keep using the pinned prompt!
			if err := e.Store.PutState(ctx, store.OwnerInstructionsKey, json.RawMessage(`{"text":"x","bad":true}`)); err != nil {
				t.Errorf("damage mid-run: %v", err)
			}
			return continualTool("inspect", `import stead; out = stead.call("context.inspect"); print("INSPECT_GOOD", isinstance(out, dict))`), nil
		}
		return provider.Result{Text: "done", Usage: &provider.Usage{Input: 5, Output: 2, TotalTokens: 7}}, nil
	}))
	e.Memory = compactionMemory(t)
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	configureContinualKernel(t, e)
	if _, err := e.SetOwnerInstructions(ctx, strPtr(""), "First rules."); err != nil {
		t.Fatal(err)
	}

	if _, err := e.Respond(ctx, id, "run 1"); err != nil {
		t.Fatalf("run 1 (damaged mid-run should still complete with pinned prompt & inspect): %v", err)
	}
	if len(reqs) != 2 || reqs[0].System != reqs[1].System {
		t.Fatalf("mid-run change altered system prompt within the same run (%d requests)", len(reqs))
	}
	if !strings.Contains(reqs[0].System, "First rules.") {
		t.Fatalf("run 1 did not pin first rules")
	}
	var sawInspectGood bool
	for _, m := range reqs[1].Messages {
		if strings.Contains(m.Text, "INSPECT_GOOD True") {
			sawInspectGood = true
		}
		if strings.Contains(m.Text, "Traceback") || strings.Contains(m.Text, "unavailable") {
			t.Fatalf("in-run context.inspect failed: %s", m.Text)
		}
	}
	if !sawInspectGood {
		t.Fatalf("in-run context.inspect did not produce INSPECT_GOOD True in step 2 messages")
	}

	// Next run fails with FailureHostInstructions and makes no model call.
	_, err := e.Respond(ctx, id, "run 2")
	var rf *RunFailure
	if !errors.As(err, &rf) || rf.RunFailure() != store.FailureHostInstructions {
		t.Fatalf("expected FailureHostInstructions, got %T %v", err, err)
	}
	if len(reqs) != 2 {
		t.Fatalf("provider should not have been called when owner instructions are unreadable")
	}

	// Repair and verify next run picks up repaired text.
	if _, err := e.SetOwnerInstructions(ctx, nil, "Repaired rules."); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "run 3"); err != nil {
		t.Fatalf("run 3 after repair: %v", err)
	}
	if len(reqs) != 3 || !strings.Contains(reqs[2].System, "Repaired rules.") {
		t.Fatalf("run 3 did not pick up repaired rules")
	}
}

func TestOwnerInstructionsEmptyPreservesSlackRoutingBackupInFoldAuthor(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var liveReqs, authorReqs []provider.Request
	e := &Engine{
		Store:  db,
		Memory: compactionMemory(t),
		Config: Config{
			BoardHome:      t.TempDir(),
			Provider:       "anthropic",
			Model:          "model-a",
			ResidentSystem: "HOUSE RESIDENT",
		},
		Models:        []provider.Model{{Provider: "anthropic", ID: "model-a", ContextWindow: 40000, Input: []string{"text"}}},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Provider: reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
			if r.Purpose == "summary" {
				authorReqs = append(authorReqs, r)
				return provider.Result{Text: "I folded the segment."}, nil
			}
			liveReqs = append(liveReqs, r)
			return provider.Result{Text: "answered"}, nil
		}),
	}
	t.Cleanup(func() { _ = e.Close() })
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}

	// No owner instructions record: empty must be byte-identical to v0.2.40.
	settings := store.DefaultResidentSettings()
	settings.Slack = store.ResidentSlack{DM: true}
	settings.BudgetTokens = 6000
	settings.TailTokens = 1000
	settings.SegmentTokens = 1000
	settings.FoldTokens = 400
	settings.FoldTargetTokens = 200
	settings.MergeFanIn = 2

	id := "resident-routing-fold"
	if err := db.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	// Stop (writes Slack routing backup) and turn back On -> step 1 gets # Slack routing backup.
	if err := e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err := e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err := e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 20; i++ {
		if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("owner topic details ", 15)}); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, id, store.Message{Role: "assistant", Text: strings.Repeat("assistant response notes ", 15)}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := e.Respond(ctx, id, "step 1"); err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if len(liveReqs) != 1 || len(authorReqs) == 0 {
		t.Fatalf("expected 1 live req and >=1 author req, got live=%d author=%d", len(liveReqs), len(authorReqs))
	}
	if !strings.Contains(liveReqs[0].System, "# Slack routing backup") {
		t.Fatalf("live req 0 missing # Slack routing backup")
	}
	if !strings.Contains(authorReqs[0].System, "# Slack routing backup") {
		t.Fatalf("author req 0 missing # Slack routing backup when owner text is empty")
	}

	// Run 2 (after routing note was acknowledged): neither live nor author retains # Slack routing backup.
	for i := 0; i < 10; i++ {
		if err := db.Append(ctx, id, store.Message{Role: "user", Text: strings.Repeat("second run details ", 15)}); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, id, store.Message{Role: "assistant", Text: strings.Repeat("second run reply ", 15)}); err != nil {
			t.Fatal(err)
		}
	}
	beforeAuthor := len(authorReqs)
	if _, err := e.Respond(ctx, id, "step 2"); err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if strings.Contains(liveReqs[1].System, "# Slack routing backup") {
		t.Fatalf("run 2 live req retained # Slack routing backup")
	}
	for i := beforeAuthor; i < len(authorReqs); i++ {
		if strings.Contains(authorReqs[i].System, "# Slack routing backup") {
			t.Fatalf("run 2 author req %d retained # Slack routing backup", i)
		}
	}
}
