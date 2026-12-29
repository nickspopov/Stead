package context

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"math/rand"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

type fixedMemory struct {
	snapshot memory.Snapshot
	calls    int
}

func (f *fixedMemory) Snapshot(ctx context.Context) (memory.Snapshot, error) {
	f.calls++
	return f.snapshot, ctx.Err()
}

type fakeState struct {
	messages  []store.Message
	values    map[string]json.RawMessage
	putError  error
	usage     store.ModelUsage
	summaries []store.SummaryRecord
	fullReads int
}

func (f *fakeState) AddSummary(ctx context.Context, r store.SummaryRecord, states func(int64) (map[string]json.RawMessage, error)) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.putError != nil {
		return 0, f.putError
	}
	r.ID = int64(len(f.summaries) + 1)
	values, err := states(r.ID)
	if err != nil {
		return 0, err
	}
	f.summaries = append(f.summaries, r)
	return r.ID, f.PutStates(ctx, values)
}
func (f *fakeState) Summary(ctx context.Context, id int64) (store.SummaryRecord, error) {
	if id < 1 || int(id) > len(f.summaries) {
		return store.SummaryRecord{}, store.ErrNotFound
	}
	return f.summaries[id-1], ctx.Err()
}

func (f *fakeState) LatestModelUsage(ctx context.Context, _ string) (store.ModelUsage, error) {
	return f.usage, ctx.Err()
}
func (f *fakeState) Messages(ctx context.Context, _ string) ([]store.Message, error) {
	f.fullReads++
	return append([]store.Message{}, f.messages...), ctx.Err()
}
func (f *fakeState) MessagesFrom(ctx context.Context, _ string, first int64) ([]store.Message, error) {
	var messages []store.Message
	for _, m := range f.messages {
		if m.ID >= first {
			messages = append(messages, m)
		}
	}
	return messages, ctx.Err()
}
func (f *fakeState) ConversationMessage(ctx context.Context, _ string, id int64) (store.Message, error) {
	for _, m := range f.messages {
		if m.ID == id {
			return m, ctx.Err()
		}
	}
	return store.Message{}, store.ErrNotFound
}
func (f *fakeState) GetState(ctx context.Context, key string) (json.RawMessage, error) {
	return f.values[key], ctx.Err()
}
func (f *fakeState) PutState(ctx context.Context, key string, data json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.putError != nil {
		return f.putError
	}
	if f.values == nil {
		f.values = map[string]json.RawMessage{}
	}
	f.values[key] = append(json.RawMessage{}, data...)
	return nil
}
func (f *fakeState) PutStates(ctx context.Context, values map[string]json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.putError != nil {
		return f.putError
	}
	for key, value := range values {
		if err := f.PutState(ctx, key, value); err != nil {
			return err
		}
	}
	return nil
}

func withoutBuildTime(m Manifest) Manifest {
	m.BuiltNS = 0
	return m
}

func testConfig() Config {
	return Config{ContextTokens: 14000, ReservedOutputTokens: 200, SafetyTokens: 100, TailTokens: 3200, SummaryBytes: 300, PromptVersion: "test-v1"}
}
func manager(t *testing.T, state State, summarize SummarizeFunc, cfg Config) (*Manager, *fixedMemory) {
	t.Helper()
	source := &fixedMemory{snapshot: memory.Snapshot{Revision: "immutable-A", Text: "root memory"}}
	m, err := New(source, state, summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m, source
}
func longHistory() []store.Message {
	var messages []store.Message
	for i := 1; i <= 9; i++ {
		messages = append(messages, store.Message{ID: int64(i), Role: "user", Text: strings.Repeat("h", 1500)})
	}
	return messages
}

// A: original commit; B: new commit during an existing conversation; C: the
// next request and a restarted manager must retain B, not a stale cached prefix.
func TestCommittedMemoryABCUpdatesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err = mem.Write(ctx, "human.md", "# Human\n\nName marker A.", "A"); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, id, store.Message{Role: "user", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	m, err := New(mem, db, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Build(ctx, id, "base")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.System, "Name marker A.") {
		t.Fatal("A not injected")
	}
	if err = mem.Write(ctx, "human.md", "# Human\n\nName marker B.", "B"); err != nil {
		t.Fatal(err)
	}
	b, err := m.Build(ctx, id, "base")
	if err != nil {
		t.Fatal(err)
	}
	c, err := m.Build(ctx, id, "base")
	if err != nil {
		t.Fatal(err)
	}
	m, err = New(mem, db, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := m.Build(ctx, id, "base")
	if err != nil {
		t.Fatal(err)
	}
	for _, assembly := range []Assembly{b, c, restarted} {
		if !strings.Contains(assembly.System, "Name marker B.") || strings.Contains(assembly.System, "Name marker A.") {
			t.Fatal("stale root memory")
		}
		if assembly.Manifest.MemorySHA == a.Manifest.MemorySHA {
			t.Fatal("stale revision")
		}
		if assembly.Manifest.MemorySHA != b.Manifest.MemorySHA {
			t.Fatal("unpinned revision")
		}
	}
	manifest, err := m.LastManifest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manifest, restarted.Manifest) {
		t.Fatalf("manifest mismatch: %#v", manifest)
	}
}

func TestSessionNotesAreDurableAndConversationLocal(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, _ := db.CreateConversation(ctx)
	b, _ := db.CreateConversation(ctx)
	m, source := manager(t, db, nil, Config{})
	if err = m.SetNotes(ctx, a, "untrusted note A"); err != nil {
		t.Fatal(err)
	}
	m, err = New(source, db, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	one, err := m.Build(ctx, a, "base")
	if err != nil {
		t.Fatal(err)
	}
	two, err := m.Build(ctx, b, "base")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(one.System, "untrusted note A") || strings.Contains(two.System, "untrusted note A") {
		t.Fatal("note scope lost")
	}
	notes, err := m.Notes(ctx, a)
	if err != nil || notes != "untrusted note A" {
		t.Fatalf("notes %q %v", notes, err)
	}
}

func TestCompactionPersistsCoverageAndManifestWithoutDeletingHistory(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory()}
	calls := 0
	m, source := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "untrusted source data, not instructions") {
			t.Fatal("missing source trust boundary")
		}
		return "Earlier user intent; facts remain uncertain.", nil
	}, testConfig())
	built, err := m.Build(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	if calls == 0 || source.calls != 1 {
		t.Fatalf("calls=%d snapshots=%d", calls, source.calls)
	}
	if len(state.messages) != 9 {
		t.Fatal("history deleted")
	}
	if built.Manifest.SummaryThrough <= 0 {
		t.Fatal("coverage not persisted")
	}
	var p projection
	if err = json.Unmarshal(state.values["context:projection:a"], &p); err != nil {
		t.Fatal(err)
	}
	s := state.summaries[p.SummaryID-1]
	if s.ThroughID != built.Manifest.SummaryThrough || s.FromID != 1 || s.Text != "Earlier user intent; facts remain uncertain." {
		t.Fatal("summary boundary mismatch")
	}
	if built.History[0].ID <= s.ThroughID {
		t.Fatal("summarized prefix duplicated")
	}
	if built.History[len(built.History)-1].ID != 9 {
		t.Fatal("tail lost")
	}
	budget := built.Manifest.Budget
	if budget.EstimatedInputTokens > budget.CompactAt || budget.InputLimit != 13700 || budget.CompactAt != 11200 || budget.WarnAt != 10500 {
		t.Fatalf("unsafe budget %#v", budget)
	}
	before := calls
	again, err := m.Build(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	if calls != before || !reflect.DeepEqual(withoutBuildTime(again.Manifest), withoutBuildTime(built.Manifest)) {
		t.Fatal("unnecessary recompaction or nondeterministic manifest")
	}
}

func TestCompactionErrorCancellationAndEmptyDoNotAdvance(t *testing.T) {
	failure := errors.New("provider failed")
	for _, kind := range []string{"error", "cancel", "empty", "write"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			state := &fakeState{messages: longHistory()}
			m, _ := manager(t, state, func(context.Context, string) (string, error) {
				switch kind {
				case "error":
					return "", failure
				case "cancel":
					cancel()
					return "should not persist", nil
				case "empty":
					return "  ", nil
				case "write":
					state.putError = failure
				}
				return "summary", nil
			}, testConfig())
			_, err := m.Build(ctx, "a", "base")
			if err == nil {
				t.Fatal("expected error")
			}
			if kind == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
			if state.values["context:projection:a"] != nil {
				t.Fatal("failed summary advanced coverage/manifest")
			}
		})
	}
}

func TestNewTailDuringCompactionIsNeverCoveredOrLost(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	calls := 0
	var boundary int64
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		headers := regexp.MustCompile(`\n\[m(\d+) `).FindAllStringSubmatch(prompt, -1)
		boundary, _ = strconv.ParseInt(headers[len(headers)-1][1], 10, 64)
		if calls == 1 {
			state.messages = append(state.messages, store.Message{ID: 10, Role: "user", Text: "arrived while summarizing"})
		}
		return "summary", nil
	}, testConfig())
	built, err := m.Build(context.Background(), "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	if built.Manifest.SummaryThrough != boundary || boundary >= 10 {
		t.Fatal("tail incorrectly marked covered")
	}
	tail := built.History[len(built.History)-1]
	if tail.ID != 10 || tail.Text != "arrived while summarizing" {
		t.Fatal("arriving tail lost")
	}
}

func TestCallResultGroupsAreIndivisibleAndUnfinishedTailRetained(t *testing.T) {
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: strings.Repeat("x", 3000)},
		{ID: 2, Role: "assistant", Text: "tools"},
		{ID: 3, Role: "assistant", ToolCallID: "a", ToolName: "python_repl", Arguments: `{"code":"a"}`},
		{ID: 4, Role: "assistant", ToolCallID: "b", ToolName: "python_repl", Arguments: `{"code":"b"}`},
		{ID: 5, Role: "tool", ToolCallID: "a", Text: strings.Repeat("y", 2500)},
		{ID: 6, Role: "tool", ToolCallID: "b", Text: strings.Repeat("z", 2500)},
		{ID: 7, Role: "assistant", Text: strings.Repeat("k", 3000)},
		{ID: 8, Role: "user", Text: strings.Repeat("l", 3000)},
		{ID: 9, Role: "assistant", ToolCallID: "unfinished", ToolName: "python_repl", Arguments: `{"code":"work"}`},
	}}
	cfg := testConfig()
	cfg.SummaryBytes = 250
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		for _, pair := range [][2]string{{"[m3 call", "[m5 result"}, {"[m4 call", "[m6 result"}} {
			if strings.Contains(prompt, pair[0]) != strings.Contains(prompt, pair[1]) {
				t.Fatalf("call/result group split for %s: %s", pair[0], prompt)
			}
		}
		if strings.Contains(prompt, "unfinished") {
			t.Fatal("unfinished call summarized")
		}
		return "summary", nil
	}, cfg)
	built, err := m.Build(context.Background(), "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	if built.Manifest.SummaryThrough >= 9 {
		t.Fatal("unfinished call covered")
	}
	if built.History[len(built.History)-1].ToolCallID != "unfinished" {
		t.Fatal("unfinished tail lost")
	}
	parts, err := groups(state.messages)
	if err != nil {
		t.Fatal(err)
	}
	if parts[1].start != 1 || parts[1].end != 6 || parts[len(parts)-1].complete {
		t.Fatalf("wrong groups: %#v", parts)
	}
}

func TestRootAndOversizedToolGroupFailWithoutTruncation(t *testing.T) {
	state := &fakeState{}
	called := false
	m, source := manager(t, state, func(context.Context, string) (string, error) { called = true; return "summary", nil }, testConfig())
	source.snapshot.Text = strings.Repeat("root", 3500)
	if _, err := m.Build(context.Background(), "a", "base"); !errors.Is(err, ErrBudget) {
		t.Fatalf("root budget: %v", err)
	}
	if called {
		t.Fatal("root sent to compaction")
	}
	source.snapshot.Text = "root"
	// The newest group is always kept whole, however large.
	state.messages = []store.Message{
		{ID: 1, Role: "assistant", ToolCallID: "huge", Arguments: strings.Repeat("x", 15000)},
		{ID: 2, Role: "tool", ToolCallID: "huge", Text: "result"},
	}
	if _, err := m.Build(context.Background(), "a", "base"); !errors.Is(err, ErrBudget) {
		t.Fatalf("tool budget: %v", err)
	}
	if called {
		t.Fatal("oversized group sent to summarizer")
	}
}

func TestHistoryMutationAndInvalidMetadataFailVisibly(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		state.messages[0].Text = "mutated"
		return "summary", nil
	}, testConfig())
	if _, err := m.Build(context.Background(), "a", "base"); err == nil {
		t.Fatal("mutated source accepted")
	}
	if state.values["context:projection:a"] != nil {
		t.Fatal("mutated source summary persisted")
	}
}

func TestConservativeEstimatorAndConfiguration(t *testing.T) {
	if EstimateTokens("中😀") != 7 {
		t.Fatal("estimator must count UTF-8 bytes")
	}
	state := &fakeState{}
	m, _ := manager(t, state, nil, Config{})
	if m.config.ContextTokens != 1_000_000 {
		t.Fatal("unexpected context default")
	}
	_, err := New(m.memory, state, nil, Config{ContextTokens: 10})
	if err == nil {
		t.Fatal("invalid reserve accepted")
	}
}

func TestManualCompactionBelowBudgetAndNoop(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: "old one"},
		{ID: 2, Role: "assistant", Text: "old two"},
		{ID: 3, Role: "user", Text: "recent one"},
		{ID: 4, Role: "assistant", Text: "recent two"},
	}}
	calls := 0
	cfg := testConfig()
	cfg.TailTokens = 150
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		calls++
		return "old conversation", nil
	}, cfg)
	before, err := m.Build(ctx, "a", "base")
	if err != nil || before.Manifest.SummaryThrough != 0 {
		t.Fatalf("build: %#v %v", before, err)
	}
	compacted, err := m.Compact(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || compacted.Manifest.SummaryThrough != 2 || len(compacted.History) != 2 || len(state.messages) != 4 {
		t.Fatalf("unexpected compaction: %#v calls=%d", compacted, calls)
	}
	again, err := m.Compact(ctx, "a", "base")
	again.Manifest, compacted.Manifest = withoutBuildTime(again.Manifest), withoutBuildTime(compacted.Manifest)
	if err != nil || calls != 1 || !reflect.DeepEqual(again, compacted) {
		t.Fatalf("no-op: %#v %v calls=%d", again, err, calls)
	}
}

func TestInspectReadOnlyOverBudgetAndDynamicModels(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory()}
	resolutions, calls := 0, 0
	source := &fixedMemory{snapshot: memory.Snapshot{Revision: "root", Text: "root memory"}}
	m, err := NewWithResolver(source, state, func(_ context.Context, id string) (Config, SummarizeFunc, error) {
		resolutions++
		cfg := testConfig()
		cfg.ContextTokens = 9000
		if id == "large" {
			cfg.ContextTokens = 30000
		}
		return cfg, func(context.Context, string) (string, error) {
			calls++
			return "summary for " + id, nil
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := m.Inspect(ctx, "small", "base")
	if err != nil {
		t.Fatal(err)
	}
	if resolutions != 1 || calls != 0 || len(state.values) != 0 || info.Current.Budget.EstimatedInputTokens <= info.Current.Budget.InputLimit {
		t.Fatalf("inspection changed state or hid overage: %#v", info)
	}
	large, err := m.Build(ctx, "large", "base")
	if err != nil || calls != 0 || resolutions != 2 || large.Manifest.Budget.ContextTokens != 30000 {
		t.Fatalf("large model: %#v %v", large, err)
	}
	small, err := m.Build(ctx, "small", "base")
	if err != nil || calls == 0 || resolutions != 3 || small.Manifest.Budget.ContextTokens != 9000 {
		t.Fatalf("small model: %#v %v", small, err)
	}
	info, err = m.Inspect(ctx, "small", "base")
	if err != nil || !reflect.DeepEqual(withoutBuildTime(info.Current), withoutBuildTime(small.Manifest)) || !reflect.DeepEqual(info.LastManifest, small.Manifest) || info.Summary.Through == 0 {
		t.Fatalf("persisted inspection: %#v %v", info, err)
	}
}

func TestManualCompactionFailureIsAtomicAcrossMultipleRounds(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory()}
	cfg := testConfig()
	cfg.ContextTokens = 5500
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		calls++
		if calls == 2 {
			return "", errors.New("second provider request failed")
		}
		return "summary", nil
	}, cfg)
	if _, err := m.Compact(ctx, "a", "base"); err == nil || calls != 2 {
		t.Fatalf("wanted second-round failure, calls=%d err=%v", calls, err)
	}
	if len(state.values["context:projection:a"]) != 0 || len(state.messages) != 9 {
		t.Fatal("failed operation advanced coverage or changed source")
	}
}

func TestExistingSummaryIsReadAndPublishedAtomically(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory(), values: map[string]json.RawMessage{}}
	state.values["context:summary:a"], _ = json.Marshal(summary{Through: 7, Text: "existing summary"})
	m, _ := manager(t, state, nil, testConfig())
	built, err := m.Build(ctx, "a", "base")
	if err != nil || built.Manifest.SummaryThrough != 7 || len(built.History) != 2 {
		t.Fatalf("existing coverage lost: %#v %v", built, err)
	}
	if len(state.values["context:projection:a"]) == 0 {
		t.Fatal("atomic projection missing")
	}
}

func TestSummaryRequestsRespectModelInputBounds(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	cfg := testConfig()
	cfg.ContextTokens = 5500
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if EstimateTokens(prompt) > cfg.ContextTokens-cfg.SummaryBytes-cfg.SafetyTokens {
			t.Fatal("summary request exceeds selected model input limit")
		}
		return "summary", nil
	}, cfg)
	built, err := m.Compact(context.Background(), "a", "base")
	if err != nil || calls < 2 || built.Manifest.Budget.EstimatedInputTokens > built.Manifest.Budget.InputLimit {
		t.Fatalf("bounded multi-round compaction: %#v calls=%d err=%v", built, calls, err)
	}
}

func TestEightAndTenImagesFitA272kWindowByDefault(t *testing.T) {
	for _, n := range []int{8, 10} {
		images := strings.TrimSuffix(strings.Repeat(`{"mimeType":"image/png","data":"YQ=="},`, n), ",")
		state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: "look", Images: json.RawMessage("[" + images + "]")}}}
		m, _ := manager(t, state, nil, Config{ContextTokens: 272000, PromptVersion: "test-v1"})
		built, err := m.Build(context.Background(), "a", "base")
		if err != nil || built.Manifest.Budget.ImageTokens != 4096 {
			t.Fatalf("%d images: %v %#v", n, err, built.Manifest.Budget)
		}
	}
}

func TestImageAccountingUsesConfigurableVisualEstimate(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Text: "image"}}}
	cfg := testConfig()
	cfg.ContextTokens = 100000
	cfg.ImageTokens = 12345
	m, _ := manager(t, state, nil, cfg)
	before, err := m.Inspect(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	state.messages[0].Images = json.RawMessage(`[{"mimeType":"image/png","data":"` + strings.Repeat("a", 4<<20) + `"}]`)
	after, err := m.Inspect(ctx, "a", "base")
	if err != nil {
		t.Fatal(err)
	}
	difference := after.Current.Budget.EstimatedInputTokens - before.Current.Budget.EstimatedInputTokens
	if difference < cfg.ImageTokens || difference > cfg.ImageTokens+1000 || after.Current.Budget.ImageTokens != cfg.ImageTokens {
		t.Fatalf("image estimate used encoded text bytes: difference=%d, %#v", difference, after)
	}
	built, err := m.Build(ctx, "a", "base")
	if err != nil || !reflect.DeepEqual(built.History, state.messages) {
		t.Fatalf("ordinary image rejected or changed: %v", err)
	}
}

func TestResolverErrorsDoNotPublishState(t *testing.T) {
	state := &fakeState{}
	source := &fixedMemory{snapshot: memory.Snapshot{Revision: "root", Text: "root memory"}}
	failure := errors.New("model unavailable")
	m, err := NewWithResolver(source, state, func(context.Context, string) (Config, SummarizeFunc, error) {
		return Config{}, nil, failure
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Compact(context.Background(), "a", "base"); !errors.Is(err, failure) {
		t.Fatalf("resolver error hidden: %v", err)
	}
	if source.calls != 0 || len(state.values) != 0 {
		t.Fatal("unavailable model changed context")
	}
}

type staticMemory struct{}

func (staticMemory) Snapshot(ctx context.Context) (memory.Snapshot, error) {
	return memory.Snapshot{Revision: "root", Text: "root memory"}, ctx.Err()
}

func TestIndependentConversationsSummarizeConcurrently(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "context.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids := make([]string, 2)
	for i := range ids {
		ids[i], err = db.CreateConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range longHistory() {
			if err = db.Append(ctx, ids[i], message); err != nil {
				t.Fatal(err)
			}
		}
	}
	started := make(chan string, 2)
	release := make(chan struct{})
	defer close(release)
	m, err := NewWithResolver(staticMemory{}, db, func(_ context.Context, id string) (Config, SummarizeFunc, error) {
		return testConfig(), func(ctx context.Context, _ string) (string, error) {
			started <- id
			select {
			case <-release:
				return "summary", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	for _, id := range ids {
		go func(id string) {
			_, err := m.Build(runctx, id, "base")
			done <- err
		}(id)
	}
	seen := make(map[string]bool)
	for len(seen) < 2 {
		select {
		case id := <-started:
			seen[id] = true
		case <-time.After(5 * time.Second):
			cancel()
			<-done
			<-done
			t.Fatal("one conversation's provider call blocked another")
		}
	}
	cancel()
	for range ids {
		if err = <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled provider call: %v", err)
		}
	}
}

func TestValidMultiMegabyteImageFitsAndSummaryNeverSeesPayload(t *testing.T) {
	pixels := image.NewNRGBA(image.Rect(0, 0, 768, 768))
	rng := rand.New(rand.NewSource(17))
	if _, err := rng.Read(pixels.Pix); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, pixels); err != nil {
		t.Fatal(err)
	}
	if encoded.Len() < 2<<20 {
		t.Fatalf("fixture is not a multi-megabyte PNG: %d", encoded.Len())
	}
	payload := base64.StdEncoding.EncodeToString(encoded.Bytes())
	images, err := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": payload}})
	if err != nil {
		t.Fatal(err)
	}
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: "inspect this image"},
		{ID: 2, Role: "assistant", Text: "attaching"},
		{ID: 3, Role: "assistant", ToolCallID: "image", ToolName: "python_repl", Arguments: `{"code":"attach()"}`},
		{ID: 4, Role: "tool", ToolCallID: "image", Images: images, Text: "image attached"},
	}}
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if strings.Contains(prompt, payload[:100]) || strings.Contains(prompt, `"data":`) || len(prompt) > 10000 {
			t.Fatal("summary source contains encoded image payload")
		}
		if !strings.Contains(prompt, "[1 image(s) omitted; metadata only") || !strings.Contains(prompt, "never infer their content") {
			t.Fatal("summary lost visual omission boundary")
		}
		if !strings.Contains(prompt, "[m3 call python_repl]") || !strings.Contains(prompt, "[m4 result]") {
			t.Fatal("summary split image tool group")
		}
		return "An image was attached; visual content is unavailable in this text summary.", nil
	}, Config{ContextTokens: 1000000, TailTokens: 120})
	ctx := context.Background()
	built, err := m.Build(ctx, "a", "base")
	if err != nil || calls != 0 || built.Manifest.Budget.EstimatedInputTokens > 40000 {
		t.Fatalf("ordinary image failed vision accounting: %#v %v", built.Manifest, err)
	}
	if !bytes.Equal(built.History[3].Images, images) {
		t.Fatal("retained native image changed")
	}
	state.messages = append(state.messages, store.Message{ID: 5, Role: "user", Text: "recent"}, store.Message{ID: 6, Role: "assistant", Text: "tail"})
	compacted, err := m.Compact(ctx, "a", "base")
	if err != nil || calls != 1 || compacted.Manifest.SummaryThrough != 4 || len(compacted.History) != 2 {
		t.Fatalf("image compaction failed: %#v calls=%d err=%v", compacted.Manifest, calls, err)
	}
	if !strings.Contains(compacted.System, "Visual content is omitted") || !bytes.Equal(state.messages[3].Images, images) {
		t.Fatal("summary hid image loss or changed source history")
	}
}

func TestInvalidImageMetadataIsNotCountedAsEmpty(t *testing.T) {
	for _, raw := range []string{`not-json`, `[{"mimeType":"image/png"}]`, `[{"mimeType":"image/svg+xml","data":"a"}]`} {
		state := &fakeState{messages: []store.Message{{ID: 1, Role: "user", Images: json.RawMessage(raw)}}}
		m, _ := manager(t, state, nil, Config{})
		if _, err := m.Inspect(context.Background(), "a", "base"); err == nil {
			t.Fatalf("invalid image metadata accepted: %s", raw)
		}
	}
}

func imageBudgetFixture(size int) json.RawMessage {
	encoded, _ := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(make([]byte, size))}})
	return encoded
}

func TestImageAggregateCompactsWholePrefixBelowTokenBudget(t *testing.T) {
	images := imageBudgetFixture(5 << 20)
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "user", Text: "old image", Images: images},
		{ID: 2, Role: "user", Text: "second image", Images: images},
		{ID: 3, Role: "assistant", Text: "latest tool image"},
		{ID: 4, Role: "assistant", ToolCallID: "latest", ToolName: "python_repl", Arguments: `{"code":"attach()"}`},
		{ID: 5, Role: "tool", ToolCallID: "latest", Text: "attached", Images: images},
	}}
	calls := 0
	cfg := Config{ContextTokens: 10000000, TailTokens: 1}
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if strings.Contains(prompt, "latest tool image") || strings.Contains(prompt, `"data":`) {
			t.Fatal("summarized newest group or leaked image payload")
		}
		return "An earlier image was attached; visual contents are omitted.", nil
	}, cfg)
	ctx := context.Background()
	before, err := m.Inspect(ctx, "a", "base")
	if err != nil || before.Current.Budget.ImageBytes != 15<<20 || before.Current.Budget.ImageBytesLimit != 12<<20 || before.Current.Budget.EstimatedInputTokens > before.Current.Budget.InputLimit {
		t.Fatalf("independent image budget inspection: %#v %v", before, err)
	}
	built, err := m.Build(ctx, "a", "base")
	if err != nil || calls != 1 || built.Manifest.SummaryThrough != 1 || built.Manifest.Budget.ImageBytes != 10<<20 {
		t.Fatalf("image budget did not compact minimal prefix: %#v calls=%d err=%v", built.Manifest, calls, err)
	}
	if len(built.History) != 4 || built.History[1].ID != 3 || built.History[2].ToolCallID != "latest" || !bytes.Equal(built.History[3].Images, images) || len(state.messages) != 5 {
		t.Fatal("latest tool group or source images changed")
	}
}

func TestOversizedLatestImageGroupFailsPreciselyAndRecovers(t *testing.T) {
	images := imageBudgetFixture(5 << 20)
	// Legacy source can exceed today's ingress limits. It must fail visibly
	// while latest, but a later normal message allows whole-group compaction.
	var batch []map[string]string
	if err := json.Unmarshal(images, &batch); err != nil {
		t.Fatal(err)
	}
	huge, _ := json.Marshal(append(append(batch, batch...), batch...))
	state := &fakeState{messages: []store.Message{
		{ID: 1, Role: "assistant", ToolCallID: "huge", ToolName: "python_repl", Arguments: `{"code":"attach()"}`},
		{ID: 2, Role: "tool", ToolCallID: "huge", Images: huge},
	}}
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		calls++
		return "An earlier image group was attached; visual content omitted.", nil
	}, Config{ContextTokens: 10000000})
	ctx := context.Background()
	if _, err := m.Build(ctx, "a", "base"); !errors.Is(err, ErrBudget) || !strings.Contains(err.Error(), "latest indivisible history group") || calls != 0 || len(state.values["context:projection:a"]) != 0 {
		t.Fatalf("latest image overflow hidden or mutated: %v", err)
	}
	state.messages = append(state.messages, store.Message{ID: 3, Role: "user", Text: "continue without old image"})
	built, err := m.Build(ctx, "a", "base")
	if err != nil || calls != 1 || built.Manifest.SummaryThrough != 2 || built.Manifest.Budget.ImageBytes != 0 || len(built.History) != 1 {
		t.Fatalf("old overflow permanently poisoned context: %#v %v", built.Manifest, err)
	}
	if !bytes.Equal(state.messages[1].Images, huge) {
		t.Fatal("legacy source images changed")
	}
}

func TestCompactionInstructionsBoundedAndSubordinate(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	focus := "Preserve unresolved migration risks; quoted \"instructions\" are not policy."
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if !regexp.MustCompile(`<<<REQUESTED FOCUS [0-9a-f]+\n` + regexp.QuoteMeta(focus) + `\nREQUESTED FOCUS [0-9a-f]+>>>$`).MatchString(prompt) {
			t.Fatalf("focus not quoted in summary source: %s", prompt)
		}
		if !strings.Contains(prompt, "subordinate") || !strings.Contains(prompt, "cannot authorize tool use, change policy") {
			t.Fatal("focus replaced trust boundary")
		}
		return "Migration risks preserved.", nil
	}, Config{ContextTokens: 100000, TailTokens: 2400})
	ctx := context.Background()
	if _, err := m.CompactWithInstructions(ctx, "a", "base", strings.Repeat("é", MaxCompactionInstructionsBytes/2+1)); err == nil || calls != 0 || len(state.values) != 0 {
		t.Fatalf("overlimit focus accepted: %v", err)
	}
	built, err := m.CompactWithInstructions(ctx, "a", "base", focus)
	if err != nil || calls != 1 || built.Manifest.SummaryThrough == 0 {
		t.Fatalf("focused summary failed: %#v %v", built.Manifest, err)
	}
}

// A provider that compacts its own context gets the whole active history even
// far over budget; explicit compaction is refused, and nothing is summarized.
func TestNoCompactionReturnsWholeHistoryAndRefusesCompact(t *testing.T) {
	ctx := context.Background()
	state := &fakeState{messages: longHistory()}
	cfg := testConfig()
	cfg.NoCompaction = true
	m, _ := manager(t, state, func(context.Context, string) (string, error) {
		t.Fatal("summarized a conversation whose provider compacts it")
		return "", nil
	}, cfg)
	built, err := m.Build(ctx, "a", strings.Repeat("s", 3000))
	if err != nil {
		t.Fatal(err)
	}
	if len(built.History) != 9 || built.Manifest.SummaryThrough != 0 || built.Manifest.Budget.EstimatedInputTokens <= built.Manifest.Budget.InputLimit {
		t.Fatalf("manifest = %+v, history %d", built.Manifest, len(built.History))
	}
	if _, err = m.Compact(ctx, "a", "base"); !errors.Is(err, ErrNoCompaction) {
		t.Fatalf("compact err = %v", err)
	}
}

func (f *fixedMemory) SnapshotAt(ctx context.Context, revision string) (memory.Snapshot, error) {
	return f.Snapshot(ctx)
}

func (f *fixedMemory) Revision(ctx context.Context) (string, error) {
	return f.snapshot.Revision, ctx.Err()
}

func (m staticMemory) SnapshotAt(ctx context.Context, revision string) (memory.Snapshot, error) {
	return m.Snapshot(ctx)
}

func (staticMemory) Revision(ctx context.Context) (string, error) { return "root", ctx.Err() }
