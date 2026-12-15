package context

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestSummaryInputIsReadableTranscriptWithoutProviderData(t *testing.T) {
	result := strings.Repeat("r", 30000) + "tail-evidence exit 0"
	messages := []store.Message{
		{ID: 41, Role: "user", Text: "please build it", Source: store.Source{Kind: "owner"}},
		{ID: 42, Role: "assistant", Text: "Building.", ProviderData: json.RawMessage(`{"thinking":"secret-thinking","signature":"sig"}`)},
		{ID: 43, Role: "assistant", ToolCallID: "c", ToolName: "python_repl", Arguments: `{"code":"run()"}`},
		{ID: 44, Role: "tool", ToolCallID: "c", ToolName: "python_repl", Text: result, Images: json.RawMessage(`[{"mimeType":"image/png","data":"QUFBQQ=="}]`)},
	}
	prompt, err := summaryPrompt(summary{}, messages, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[m41 user owner]\nplease build it", "[m42 assistant]\nBuilding.", "[m43 call python_repl]\nrun()", "[m44 result python_repl]\nrrr",
		"bytes elided; full text: recall.read(44)", "tail-evidence exit 0", "[1 image(s) omitted"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("transcript lacks %q", want)
		}
	}
	if strings.Contains(prompt, "secret-thinking") || strings.Contains(prompt, "QUFBQQ") || len(prompt) > 4*clipEnd+4000 {
		t.Fatalf("provider data, image bytes or an unclipped result reached the summarizer (%d bytes)", len(prompt))
	}
}

func TestSummaryPromptIsStructuredAndUpdatesPrevious(t *testing.T) {
	messages := []store.Message{{ID: 7, Role: "user", Text: "next"}}
	first, err := summaryPrompt(summary{}, messages, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"## Status as of [m7]", "## Current request", "## Instructions, decisions and grants", "## Done", "## Current step and next action", "## Still running", "## Kernel variables", "## Files, commits and IDs", "## Where to look", "about 5k tokens", "as [mN]"} {
		if !strings.Contains(first, section) {
			t.Errorf("prompt lacks %q", section)
		}
	}
	if strings.Contains(first, "PREVIOUS SUMMARY") || strings.Contains(first, "Update the previous summary") {
		t.Fatal("first summary asks for an update")
	}
	update, err := summaryPrompt(summary{ID: 3, Through: 6, Text: "old state"}, messages, "")
	if err != nil || !strings.Contains(update, "Update the previous summary, which covers the conversation through [m6]") || !strings.Contains(update, "old state\nPREVIOUS SUMMARY") {
		t.Fatalf("update prompt: %v\n%s", err, update)
	}
}

// Provider data a request to the current model would not carry neither counts
// nor triggers compaction, so a model switch is not a reason to compact.
func TestForeignProviderDataDoesNotCountOrTriggerCompaction(t *testing.T) {
	native := json.RawMessage(`{"model":"p/old","blob":"` + strings.Repeat("x", 20000) + `"}`)
	state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: "hi"}, {ID: 2, Role: "assistant", Text: "hello", ProviderData: native}}}
	cfg := testConfig()
	cfg.Model = "p/new"
	cfg.ProviderData = func(raw json.RawMessage) (json.RawMessage, error) {
		if strings.Contains(string(raw), cfg.Model) {
			return raw, nil
		}
		return nil, nil
	}
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		t.Fatal("foreign provider data caused compaction")
		return "", nil
	}, cfg)
	built, err := m.Build(context.Background(), "a", "base")
	if err != nil || built.Manifest.SummaryThrough != 0 || built.Manifest.Budget.EstimatedInputTokens > 1000 {
		t.Fatalf("foreign data counted: %#v %v", built.Manifest.Budget, err)
	}
	cfg.Model = "p/old"
	m, _ = manager(t, state, nil, cfg)
	if info, err := m.Inspect(context.Background(), "a", "base"); err != nil || info.Current.Budget.EstimatedInputTokens < 20000 {
		t.Fatalf("own provider data not counted: %#v %v", info.Current.Budget, err)
	}
}

func TestTailRequestAndHostBlockAfterCompaction(t *testing.T) {
	var messages []store.Message
	for i := int64(1); i <= 9; i++ {
		m := store.Message{ID: i, Role: "assistant", Text: strings.Repeat("a", 1100)}
		if i == 2 {
			m = store.Message{ID: i, Role: "user", Text: "OWNER-REQUEST build the thing", Source: store.Source{Kind: "owner"}}
		}
		if i == 3 {
			m = store.Message{ID: i, Role: "user", Text: "[subagent-done x] report", Source: store.Source{Kind: "subagent", Name: "x"}}
		}
		messages = append(messages, m)
	}
	state := &fakeState{messages: messages}
	cfg := testConfig()
	hostCalls := 0
	cfg.HostState = func(context.Context) string {
		hostCalls++
		return "Children: worker (c1) running\nKernel variables: draft"
	}
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "the summary", nil }, cfg)
	built, err := m.Compact(context.Background(), "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	// The tail is the newest whole groups within TailTokens (2400): two of about 1.1k.
	if built.Manifest.SummaryThrough != 7 || len(built.History) != 2 || built.Manifest.SummaryID != 1 {
		t.Fatalf("tail = %d messages after %d", len(built.History), built.Manifest.SummaryThrough)
	}
	for _, want := range []string{"# History summary S1: messages [m1] to [m7]", `"the summary"`, "# Latest request [m2], verbatim from the owner", `"OWNER-REQUEST build the thing"`,
		"# Context compaction (host)", "stead.recall.read(message_id)", "Children: worker (c1) running\nKernel variables: draft"} {
		if !strings.Contains(built.System, want) {
			t.Errorf("system lacks %q", want)
		}
	}
	again, err := m.Build(context.Background(), "a", "base")
	if err != nil || again.System != built.System || hostCalls != 1 {
		t.Fatalf("post-compaction system text is not stable: %v, host calls %d", err, hostCalls)
	}
	// A request in the verbatim tail is not repeated.
	state.messages = append(state.messages, store.Message{ID: 10, Role: "user", Text: "newer", Source: store.Source{Kind: "agent", Relation: "parent"}})
	if got := coveredRequest(state.messages, summary{Through: 7}, store.Message{}); got.ID != 0 {
		t.Fatalf("tail request repeated: %d", got.ID)
	}
}

// Thresholds follow the provider-reported prompt size when there is one:
// warn once at 75%, compact at 80%, and warn again after a compaction.
func TestWarnOnceThenCompactAtThreshold(t *testing.T) {
	state := &fakeState{messages: longHistory()[:6]}
	cfg := testConfig()
	cfg.Model = "p/m"
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) { calls++; return "summary", nil }, cfg)
	ctx := context.Background()
	build := func(promptTokens int) Assembly {
		t.Helper()
		if promptTokens > 0 {
			manifest, _ := m.LastManifest(ctx, "a")
			state.usage = store.ModelUsage{Model: "p/m", PromptTokens: promptTokens, StartedNS: manifest.BuiltNS + 1}
		}
		built, err := m.Build(ctx, "a", "base")
		if err == nil {
			err = m.Delivered(ctx, "a", built)
		}
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	if built := build(0); built.Warning != "" || calls != 0 {
		t.Fatalf("unanchored bytes below a third of the window warned: %q", built.Warning)
	}
	if built := build(10000); built.Warning != "" || calls != 0 { // 71%
		t.Fatalf("early warning %q", built.Warning)
	}
	first := build(10600) // 75.7%
	if !strings.HasPrefix(first.Warning, "[host context] The context is at about 75%") || !strings.Contains(first.Warning, "At 80% older messages are replaced by a summary") || calls != 0 {
		t.Fatalf("warning %q calls %d", first.Warning, calls)
	}
	if again := build(10700); again.Warning != "" {
		t.Fatal("warned twice in one approach")
	}
	compacted := build(11200) // exactly 80%
	if calls != 1 || compacted.Manifest.SummaryThrough == 0 || compacted.Warning != "" {
		t.Fatalf("compaction at 80%%: calls %d %#v", calls, compacted.Manifest.Budget)
	}
	if rewarned := build(10600); rewarned.Warning == "" {
		t.Fatal("warning not reset after compaction")
	}
}

// Only the automatic path delivers the warning; an explicit no-op compaction
// in the warning band leaves it for the next foreground build.
func TestExplicitNoopDoesNotConsumeWarning(t *testing.T) {
	state := &fakeState{messages: longHistory()[:6]}
	cfg := testConfig()
	cfg.Model, cfg.TailTokens = "p/m", 25000
	m, _ := manager(t, state, nil, cfg)
	ctx := context.Background()
	if _, err := m.Build(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	manifest, _ := m.LastManifest(ctx, "a")
	state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 10600, StartedNS: manifest.BuiltNS + 1}
	if built, err := m.Compact(ctx, "a", "base"); err != nil || built.Warning != "" {
		t.Fatalf("explicit no-op: %q %v", built.Warning, err)
	}
	manifest, _ = m.LastManifest(ctx, "a")
	state.usage.StartedNS = manifest.BuiltNS + 1
	if built, err := m.Build(ctx, "a", "base"); err != nil || built.Warning == "" {
		t.Fatalf("foreground build lost the warning: %v", err)
	}
}

// A failed automatic compaction whose request still fits the hard limit
// does not fail the turn: the receipt records it and the request goes out
// uncompacted. After three such failures automatic compaction stops, the
// model is told once, and a request over the hard limit fails clearly.
func TestFailedAutomaticCompactionSendsFittingRequestAndStops(t *testing.T) {
	state := &fakeState{messages: longHistory()[:7]}
	cfg := testConfig()
	cfg.Model = "p/m"
	calls := 0
	fail := true
	unsupported := &SummaryFailure{Class: "agy_summary_unsupported", Err: errors.New("provider failed (agy_summary_unsupported): no")}
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		calls++
		if fail {
			return "", unsupported
		}
		return "summary", nil
	}, cfg)
	ctx := context.Background()
	// Anchored at 85% of the window: compaction is due, the request fits.
	anchor := func() {
		manifest, _ := m.LastManifest(ctx, "a")
		state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 11900, StartedNS: manifest.BuiltNS + 1}
	}
	if _, err := m.Build(ctx, "a", "base"); err != nil || calls != 0 {
		t.Fatalf("unanchored build: %v", err)
	}
	var warnings []string
	for i := 0; i < 4; i++ {
		anchor()
		built, err := m.Build(ctx, "a", "base")
		if err != nil || built.Manifest.SummaryThrough != 0 || len(built.History) != 7 {
			t.Fatalf("build %d: %v", i, err)
		}
		if err = m.Delivered(ctx, "a", built); err != nil {
			t.Fatal(err)
		}
		warnings = append(warnings, built.Warning)
	}
	history, err := ReadCompactions(ctx, state, "a")
	if err != nil || calls != 3 || len(history) != 3 || history[2].Class != "agy_summary_unsupported" || history[2].Trigger != TriggerAutomatic ||
		history[2].Error != "Compaction provider request failed (agy_summary_unsupported); previous projection preserved." {
		t.Fatalf("calls %d receipts %#v %v", calls, history, err)
	}
	if !strings.HasPrefix(warnings[0], "[host context] The context is at about 85%") || warnings[1] != "" || !strings.Contains(warnings[2], "Automatic compaction failed 3 times in a row and is stopped") || warnings[3] != "" {
		t.Fatalf("notices %q", warnings)
	}
	state.messages = append(state.messages, store.Message{ID: 8, Role: "user", Text: strings.Repeat("o", 4000)})
	state.usage = store.ModelUsage{}
	if _, err := m.Build(ctx, "a", "base"); !errors.Is(err, ErrCompactionStopped) || calls != 3 {
		t.Fatalf("over the limit: %v calls %d", err, calls)
	}
	fail = false
	if _, err := m.Compact(ctx, "a", "base"); err != nil || calls != 4 {
		t.Fatalf("explicit compaction: %v", err)
	}
	history, err = ReadCompactions(ctx, state, "a")
	if err != nil || len(history) != 4 || history[3].Trigger != TriggerExplicit || history[3].Status != "completed" || automaticFailures(history) != 0 || history[0].StartedNS == 0 || history[0].FinishedNS < history[0].StartedNS {
		t.Fatalf("receipt history %#v %v", history, err)
	}
}

func TestCompactionReceiptHistoryIsBoundedAndReadsLegacyReceipt(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{values: map[string]json.RawMessage{"context:compaction:a": json.RawMessage(`{"status":"completed","attempts":1,"through":7}`)}}
	history, err := ReadCompactions(ctx, state, "a")
	if err != nil || len(history) != 1 || history[0].Through != 7 {
		t.Fatalf("legacy receipt %#v %v", history, err)
	}
	for i := 0; i < 30; i++ {
		history = withAttempt(history, CompactionAttempt{Status: "failed", Through: int64(i)})
	}
	if len(history) != maxCompactionReceipts || history[len(history)-1].Through != 29 {
		t.Fatalf("history %d entries", len(history))
	}
}

// A summary stored inline by older builds becomes the first record at the
// next build without a model call; later records chain to it cumulatively.
func TestLegacySummaryMigratesAndRecordsChain(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory(), values: map[string]json.RawMessage{
		"context:projection:a": json.RawMessage(`{"summary":{"through":3,"text":"legacy summary"},"manifest":{"summaryThrough":3}}`),
	}}
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "legacy summary\nPREVIOUS SUMMARY") || strings.Contains(prompt, "[m3 ") {
			t.Fatal("update does not start from the migrated summary")
		}
		return "updated summary", nil
	}, testConfig())
	inspected, err := m.Inspect(ctx, "a", "base")
	if err != nil || len(state.summaries) != 0 || inspected.Summary.Through != 3 {
		t.Fatalf("inspection migrated or lost the legacy summary: %#v %v", inspected, err)
	}
	built, err := m.Compact(ctx, "a", "base")
	if err != nil || calls != 1 || len(state.summaries) != 2 {
		t.Fatalf("migration: calls %d records %d %v", calls, len(state.summaries), err)
	}
	legacy, current := state.summaries[0], state.summaries[1]
	if legacy.FromID != 1 || legacy.ThroughID != 3 || legacy.Text != "legacy summary" || legacy.Model != "" ||
		current.PreviousID != 1 || current.FromID != 1 || current.ThroughID != built.Manifest.SummaryThrough || current.Text != "updated summary" {
		t.Fatalf("records %#v", state.summaries)
	}
	var p projection
	if err := json.Unmarshal(state.values["context:projection:a"], &p); err != nil || p.SummaryID != 2 || p.Legacy != nil {
		t.Fatalf("projection %#v %v", p, err)
	}
}

// Regression: the request sent after compaction includes the frozen host block
// and the pinned request; when they do not fit, the verbatim tail shrinks by
// whole groups, and when nothing can shrink the compaction fails clearly.
func TestCompactedRequestFitsWithHostBlockAndPinnedRequest(t *testing.T) {
	for _, tc := range []struct {
		request int
		tail    int
		fails   bool
	}{{0, 2, false}, {9000, 1, false}, {14000, 0, true}} {
		messages := longHistory()
		messages[0] = store.Message{ID: 1, Role: "user", Text: "REQUEST " + strings.Repeat("r", tc.request), Source: store.Source{Kind: "owner"}}
		state := &fakeState{messages: messages}
		cfg := testConfig()
		cfg.HostState = func(context.Context) string { return strings.Repeat("J", 12000) }
		m, _ := manager(t, state, func(context.Context, string) (string, error) { return "summary", nil }, cfg)
		built, err := m.Compact(context.Background(), "a", "base")
		if tc.fails {
			if !errors.Is(err, ErrBudget) || len(state.summaries) != 0 {
				t.Fatalf("request %d: %v", tc.request, err)
			}
			continue
		}
		budget := built.Manifest.Budget
		if err != nil || len(built.History) != tc.tail || len(built.System) > budget.InputLimit || budget.EstimatedInputTokens < len(built.System) || budget.EstimatedInputTokens > budget.InputLimit ||
			!strings.Contains(built.System, "REQUEST") || !strings.Contains(built.System, "[... more;") {
			t.Fatalf("request %d: tail %d system %d estimate %d limit %d %v", tc.request, len(built.History), len(built.System), budget.EstimatedInputTokens, budget.InputLimit, err)
		}
	}
}

// Regression: migrating a legacy summary pins the owner request it covers.
func TestLegacyMigrationPinsCoveredRequest(t *testing.T) {
	messages := longHistory()[:4]
	messages[0] = store.Message{ID: 1, Role: "user", Text: "exact request magic", Source: store.Source{Kind: "owner"}}
	state := &fakeState{messages: messages, values: map[string]json.RawMessage{"context:projection:a": json.RawMessage(`{"summary":{"through":2,"text":"legacy"}}`)}}
	m, _ := manager(t, state, nil, testConfig())
	built, err := m.Build(context.Background(), "a", "base")
	if err != nil || !strings.Contains(built.System, "# Latest request [m1], verbatim from the owner") || !strings.Contains(built.System, "exact request magic") {
		t.Fatalf("migrated request not pinned: %v", err)
	}
}

// Regression: a provider overflow compacts past the preferred tail, keeping
// only the newest group, and fails instead of reporting success when there is
// nothing to compact.
func TestOverflowCompactionOutranksPreferredTail(t *testing.T) {
	cfg := testConfig()
	cfg.TailTokens = 25000
	state := &fakeState{messages: longHistory()[:5]}
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) { calls++; return "summary", nil }, cfg)
	built, err := m.CompactOverflow(context.Background(), "a", "base")
	receipt, _ := ReadLastCompaction(context.Background(), state, "a")
	if err != nil || calls != 1 || len(built.History) != 1 || built.Manifest.SummaryThrough != 4 || receipt.Trigger != TriggerOverflow || receipt.Status != "completed" {
		t.Fatalf("overflow: calls %d history %d receipt %#v %v", calls, len(built.History), receipt, err)
	}
	if _, err = m.CompactOverflow(context.Background(), "a", "base"); !errors.Is(err, ErrBudget) || calls != 1 {
		t.Fatalf("nothing left to compact: %v", err)
	}
	if receipt, _ = ReadLastCompaction(context.Background(), state, "a"); receipt.Status != "failed" {
		t.Fatalf("no-progress overflow recorded as %#v", receipt)
	}
}

// Regression: between 80% and the hard limit with nothing to summarize,
// automatic builds write no receipts, so they neither crowd out the history
// nor reset the failure count.
func TestNothingEligibleWritesNoAutomaticReceipt(t *testing.T) {
	state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: strings.Repeat("x", 10000)}}}
	cfg := testConfig()
	cfg.Model = "p/m"
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		t.Fatal("nothing to summarize")
		return "", nil
	}, cfg)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		manifest, _ := m.LastManifest(ctx, "a")
		state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 12000, StartedNS: manifest.BuiltNS + 1}
		if _, err := m.Build(ctx, "a", "base"); err != nil {
			t.Fatal(err)
		}
	}
	if history, err := ReadCompactions(ctx, state, "a"); err != nil || len(history) != 0 {
		t.Fatalf("receipts %#v %v", history, err)
	}
}

// Without a provider-reported size the 75%/80% thresholds use a third of the
// byte count; the hard limit still uses all of it.
func TestUnanchoredThresholdsUseAThirdOfBytes(t *testing.T) {
	state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: strings.Repeat("a", 6000)}, {ID: 2, Role: "user", Text: strings.Repeat("b", 6000)}}}
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		t.Fatal("compacted at 12k bytes of a 14k window")
		return "", nil
	}, testConfig())
	built, err := m.Build(context.Background(), "a", "base")
	if err != nil || built.Warning != "" || built.Manifest.Budget.EstimateBasis != "bytes" || built.Manifest.Budget.EstimatedInputTokens < built.Manifest.Budget.CompactAt {
		t.Fatalf("%q %#v %v", built.Warning, built.Manifest.Budget, err)
	}
}

// Regression: after a failed automatic compaction the request is rebuilt from
// the history as it is now, and a notice that would push it over the hard
// limit is not attached.
func TestFallbackIsRebuiltFromCurrentHistoryAndBudgetsNotices(t *testing.T) {
	cfg := testConfig()
	cfg.Model = "p/m"
	state := &fakeState{messages: longHistory()[:6]}
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		state.messages = append(state.messages, store.Message{ID: 7, Role: "user", Text: "new correction"})
		return "", errors.New("provider down")
	}, cfg)
	ctx := context.Background()
	first, err := m.Build(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 11900, StartedNS: first.Manifest.BuiltNS + 1}
	next, err := m.Build(ctx, "a", "base")
	if err != nil || len(next.History) != 7 || next.History[6].Text != "new correction" {
		t.Fatalf("fallback sent %d of %d rows: %v", len(next.History), len(state.messages), err)
	}
	// Just under the hard limit, the warning does not fit and is not attached.
	state = &fakeState{messages: longHistory()[:6]}
	m, _ = manager(t, state, nil, cfg)
	if first, err = m.Build(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	limit := first.Manifest.Budget.InputLimit
	state.usage = store.ModelUsage{Model: "p/m", PromptTokens: limit - 1, StartedNS: first.Manifest.BuiltNS + 1}
	next, err = m.Build(ctx, "a", "base")
	if err != nil || next.Manifest.Budget.EstimatedInputTokens+EstimateTokens(next.Warning) > limit {
		t.Fatalf("estimate %d plus notice %d exceeds %d: %v", next.Manifest.Budget.EstimatedInputTokens, EstimateTokens(next.Warning), limit, err)
	}
}

// Regression: a reset failure count also resets the stop notice, so a later
// stop is announced again.
func TestStopNoticeRepeatsAfterTheBreakerResets(t *testing.T) {
	cfg := testConfig()
	cfg.Model = "p/m"
	state := &fakeState{messages: longHistory()[:6]}
	m, _ := manager(t, state, nil, cfg)
	ctx := context.Background()
	if _, err := m.Build(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	failThrice := func() string {
		notices := ""
		for i := 0; i < 3; i++ {
			last, _ := m.LastManifest(ctx, "a")
			state.usage = store.ModelUsage{Model: "p/m", PromptTokens: 11900, StartedNS: last.BuiltNS + 1}
			next, err := m.Build(ctx, "a", "base")
			if err == nil {
				err = m.Delivered(ctx, "a", next)
			}
			if err != nil {
				t.Fatal(err)
			}
			notices += next.Warning
		}
		return notices
	}
	if !strings.Contains(failThrice(), "is stopped") {
		t.Fatal("first stop not announced")
	}
	cfg.TailTokens = 25000
	explicit, _ := manager(t, state, nil, cfg)
	if _, err := explicit.Compact(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(failThrice(), "is stopped") {
		t.Fatal("second stop silent after a successful explicit compaction reset the count")
	}
}
