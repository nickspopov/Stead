package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

// countingStore counts the per-record reads of a build.
type countingStore struct {
	*meteredStore
	summaries, foldAts int
}

func (s *countingStore) Summary(ctx context.Context, id int64) (store.SummaryRecord, error) {
	s.summaries++
	return s.Store.Summary(ctx, id)
}
func (s *countingStore) FoldAt(ctx context.Context, conversation string, level int, from int64) (store.SummaryRecord, error) {
	s.foldAts++
	return s.Store.FoldAt(ctx, conversation, level, from)
}

// fakeFolds is a summarizer that numbers its folds and merges.
type fakeFolds struct {
	mu            sync.Mutex
	folds, merges int
	lastMerge     string
}

func (f *fakeFolds) summarize(_ context.Context, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(prompt, "Merge your own consecutive folds") {
		f.merges++
		f.lastMerge = prompt
		return fmt.Sprintf("I merged part %d.", f.merges), nil
	}
	f.folds++
	return fmt.Sprintf("I did part %d.", f.folds), nil
}

func (f *fakeFolds) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.folds + f.merges
}

func appendExchanges(t *testing.T, s *store.Store, id string, n int) {
	t.Helper()
	for i := range n {
		if _, err := s.AppendBatch(context.Background(), id, []store.Message{
			{Role: "user", Text: fmt.Sprintf("request %d ", i) + strings.Repeat("q", 1200), Source: store.Source{Kind: "owner"}},
			{Role: "assistant", Text: fmt.Sprintf("answer %d ", i) + strings.Repeat("a", 1200)},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func historyIDs(t *testing.T, s *store.Store, id string) []int64 {
	t.Helper()
	rows, err := s.TimedMessagesFrom(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, len(rows))
	for i, msg := range rows {
		ids[i] = msg.ID
	}
	return ids
}

func levels(t *testing.T, s *store.Store, folds []int64) map[int]int {
	t.Helper()
	count := map[int]int{}
	for _, id := range folds {
		f, err := s.Summary(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		count[f.Level]++
	}
	return count
}

// round prepares in the background, builds a step and accepts it, and
// returns it with the summarizer calls the build itself made.
func round(t *testing.T, m *Manager, s *store.Store, id string, settings store.ResidentSettings, f *fakeFolds) (Assembly, int) {
	t.Helper()
	ctx := context.Background()
	if _, err := m.Prepare(ctx, id, settings, 1, 1000); err != nil {
		t.Fatal(err)
	}
	before := f.calls()
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	checkLayout(t, &meteredStore{Store: s}, built.Manifest, historyIDs(t, s, id))
	return built, f.calls() - before
}

// Growth far past the R1 wedge (103 L1 records): with background
// preparation a step calls the summarizer only for the partial segment and
// the merges it completes, every level stays within
// the fan-in, the step reads one record per visible fold and no whole
// history, and a restart reuses what was prepared.
func TestResidentGrowthStaysBoundedAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings := residentSettings()
	f := &fakeFolds{}
	cfg := residentConfig()
	cfg.Model = "fake/model-a"
	counted := &countingStore{meteredStore: &meteredStore{Store: db}}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, counted, f.summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var visible []int64
	for r := range 24 {
		if r == 12 {
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err = store.Open(path); err != nil {
				t.Fatal(err)
			}
			counted = &countingStore{meteredStore: &meteredStore{Store: db}}
			if m, err = New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, counted, f.summarize, cfg); err != nil {
				t.Fatal(err)
			}
			// Prepared before the restart: the first build applies it with no call.
			before := f.calls()
			if _, err := m.BuildStep(ctx, id, "base", settings); err != nil || f.calls() != before {
				t.Fatalf("restart build: calls=%d err=%v", f.calls()-before, err)
			}
		}
		appendExchanges(t, db, id, 10)
		counted.summaries, counted.full = 0, 0
		if _, err := m.Prepare(ctx, id, settings, 1, 1000); err != nil {
			t.Fatal(err)
		}
		counted.summaries = 0
		before := f.calls()
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatalf("round %d: %v", r, err)
		}
		// Preparation leaves the partial segment and the merges it completes.
		if f.calls()-before > 3 {
			t.Fatalf("round %d: the step made %d summarizer calls after preparation", r, f.calls()-before)
		}
		if counted.full != 0 || counted.summaries != len(visible) {
			t.Fatalf("round %d: %d full reads, %d record reads for %d visible folds", r, counted.full, counted.summaries, len(visible))
		}
		if err = db.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
		checkLayout(t, &meteredStore{Store: db}, built.Manifest, historyIDs(t, db, id))
		for level, n := range levels(t, db, built.Manifest.Folds) {
			if n > settings.FanIn() {
				t.Fatalf("round %d: %d visible L%d folds", r, n, level)
			}
		}
		visible = built.Manifest.Folds
	}
	l1 := 0
	for from := int64(0); ; {
		next, err := db.NextMessageIDs(ctx, id, []int64{from})
		if err != nil || next[0] == 0 {
			break
		}
		r, err := db.FoldAt(ctx, id, 1, next[0])
		if err != nil {
			break
		}
		l1++
		from = r.ThroughID
	}
	shown := levels(t, db, visible)
	if l1 <= 103 || shown[3] == 0 || len(visible) > 4*settings.FanIn() {
		t.Fatalf("%d L1 records, visible levels %v", l1, shown)
	}
	// Merges are written from the children: headers with ranges, dates and
	// the writing model, and the children's text.
	if !strings.Contains(f.lastMerge, ", written by fake/model-a): [m") || !strings.Contains(f.lastMerge, " (UTC") || !strings.Contains(f.lastMerge, "\nI merged part ") && !strings.Contains(f.lastMerge, "\nI did part ") {
		t.Fatalf("merge prompt:\n%s", f.lastMerge)
	}
	// A gap in an accepted mixed-level layout is refused.
	broken := append(append([]int64(nil), visible[:1]...), visible[2:]...)
	data, _ := json.Marshal(projection{Manifest: Manifest{Folds: broken, SummaryThrough: boundary(t, db, visible)}})
	if err = db.PutState(ctx, "context:projection:"+id, data); err != nil {
		t.Fatal(err)
	}
	if _, err = m.BuildStep(ctx, id, "base", settings); err == nil || !strings.Contains(err.Error(), "uncovered") {
		t.Fatalf("gap accepted: %v", err)
	}
}

// boundary returns the end of a fold list's last record.
func boundary(t *testing.T, s *store.Store, folds []int64) int64 {
	t.Helper()
	f, err := s.Summary(context.Background(), folds[len(folds)-1])
	if err != nil {
		t.Fatal(err)
	}
	return f.ThroughID
}

// Preparation is background work: it writes records only, at most maxCalls
// per pass, never while the Resident is not On at its epoch, and nothing
// when its call is cancelled.
func TestPrepareWritesRecordsOnly(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 12)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	settings := residentSettings()
	if calls, err := m.Prepare(ctx, id, settings, 1, 2); err != nil || calls != 2 || f.calls() != 2 {
		t.Fatalf("calls=%d summarizer=%d err=%v", calls, f.calls(), err)
	}
	if calls, err := m.Prepare(ctx, id, settings, 1, 100); err != nil || calls == 0 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if calls, err := m.Prepare(ctx, id, settings, 1, 100); err != nil || calls != 0 {
		t.Fatalf("a second pass called the summarizer %d times (%v)", calls, err)
	}
	if data, err := s.GetState(ctx, "context:projection:"+id); err != nil || len(data) != 0 {
		t.Fatalf("Prepare wrote the projection: %s %v", data, err)
	}
	// Whole segments only: the records end before the protected tail, and
	// the partial segment after them is left to a step that needs it.
	rows, _ := s.TimedMessagesFrom(ctx, id, 0)
	end, _ := foldable(rows, settings.TailTokens, residentConfig())
	var last int64
	for from := ids[0]; ; {
		r, err := s.FoldAt(ctx, id, 1, from)
		if err != nil {
			break
		}
		last = r.ThroughID
		next, _ := s.NextMessageIDs(ctx, id, []int64{last})
		from = next[0]
	}
	if last == 0 || last >= rows[end-1].ID {
		t.Fatalf("prepared through [m%d], foldable through [m%d]", last, rows[end-1].ID)
	}

	if err := s.TransitionResident(ctx, id, 1, store.ResidentOn, store.ResidentStopping); err != nil {
		t.Fatal(err)
	}
	appendExchanges(t, s.Store, id, 6)
	before := f.calls()
	if _, err := m.Prepare(ctx, id, settings, 1, 100); !errors.Is(err, store.ErrInvalidState) || f.calls() != before {
		t.Fatalf("Prepare while stopping: calls=%d err=%v", f.calls()-before, err)
	}

	s2, id2, ids2 := residentStore(t, 12)
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	m2 := residentManager(t, s2, func(context.Context, string) (string, error) { cancel(); return "I folded this.", nil })
	if calls, err := m2.Prepare(cancelled, id2, settings, 1, 100); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if _, err := s2.FoldAt(ctx, id2, 1, ids2[0]); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cancelled preparation stored a record: %v", err)
	}
}

// A preparation call that returns after the step wrote and accepted the
// same start keeps the step's record, and both go on from it.
func TestLatePreparationKeepsTheFirstRecord(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 12)
	entered, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	m := residentManager(t, s, func(_ context.Context, prompt string) (string, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			close(entered)
			<-release
			return "I am late.", nil
		}
		return fmt.Sprintf("I did part %d.", n), nil
	})
	settings := residentSettings()
	done := make(chan error)
	go func() {
		_, err := m.Prepare(ctx, id, settings, 1, 100)
		done <- err
	}()
	<-entered
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if first, err := s.FoldAt(ctx, id, 1, ids[0]); err != nil || first.Text == "I am late." {
		t.Fatalf("first record %+v (%v)", first, err)
	}
	again, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	checkLayout(t, s, again.Manifest, historyIDs(t, s.Store, id))
}

// A merge-only step keeps the boundary, the verbatim history and the
// carried times; a record prepared under a wider fan-in is used after the
// fan-in shrinks; an overflow may merge any two records of a level.
func TestMergeOnlyStepAndFanInChange(t *testing.T) {
	ctx := context.Background()
	s, id, first := residentStore(t, 0)
	var folds []int64
	var through int64
	for i := range 6 {
		ids, err := s.AppendBatch(ctx, id, []store.Message{
			{Role: "user", Text: fmt.Sprintf("small request %d", i), Source: store.Source{Kind: "owner"}},
			{Role: "assistant", Text: fmt.Sprintf("small answer %d", i)},
		})
		if err != nil {
			t.Fatal(err)
		}
		from := ids[0]
		if i == 0 {
			from = first[0]
		}
		r, err := s.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: from, ThroughID: ids[1], Text: fmt.Sprintf("I answered %d.", i), Model: "fake/model-a", CreatedNS: 1, Level: 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		folds, through = append(folds, r.ID), ids[1]
	}
	// The newest group is always verbatim; this one keeps the step over the budget.
	if _, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "current " + strings.Repeat("q", 20000), Source: store.Source{Kind: "owner"}}}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(projection{Manifest: Manifest{Folds: folds, SummaryThrough: through}})
	if err := s.PutState(ctx, "context:projection:"+id, data); err != nil {
		t.Fatal(err)
	}
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	settings := residentSettings()

	// Over the budget with nothing to fold or merge at fan-in 8: sent as is.
	wide := settings
	wide.MergeFanIn = 8
	plain, err := m.BuildStep(ctx, id, "base", wide)
	if err != nil || f.calls() != 0 || !reflect.DeepEqual(plain.Manifest.Folds, folds) {
		t.Fatalf("calls=%d folds=%v err=%v", f.calls(), plain.Manifest.Folds, err)
	}
	if plain.Manifest.Budget.EstimatedInputTokens/3 < settings.BudgetTokens {
		t.Fatal("fixture under the budget")
	}
	if calls, err := m.Prepare(ctx, id, settings, 1, 10); err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	narrow := settings
	narrow.MergeFanIn = 2
	merged, err := m.BuildStep(ctx, id, "base", narrow)
	if err != nil || f.calls() != 1 {
		t.Fatalf("calls=%d err=%v", f.calls(), err)
	}
	if len(merged.Manifest.Folds) != 3 || merged.Manifest.Folds[1] != folds[4] {
		t.Fatalf("folds %v from %v", merged.Manifest.Folds, folds)
	}
	if record, _ := s.Summary(ctx, merged.Manifest.Folds[0]); record.Level != 2 || record.ThroughID != boundary(t, s.Store, folds[:4]) {
		t.Fatalf("merged record %+v", record)
	}
	a, b := acceptedManifest(t, plain, id), acceptedManifest(t, merged, id)
	if a.SummaryThrough != b.SummaryThrough || !reflect.DeepEqual(a.HistoryIDs, b.HistoryIDs) || a.OwnerNS != b.OwnerNS || a.TurnNS != b.TurnNS || !reflect.DeepEqual(plain.History, merged.History) {
		t.Fatal("a merge-only step moved the boundary or changed the verbatim history")
	}
	if !strings.Contains(merged.System, "(L2): [m") || !strings.Contains(f.lastMerge, "I answered 3.") || strings.Contains(f.lastMerge, "I answered 4.") {
		t.Fatalf("system or merge prompt:\n%s\n%s", merged.System, f.lastMerge)
	}
	if err = s.PutStates(ctx, merged.Accept); err != nil {
		t.Fatal(err)
	}

	// Nothing to fold and no tier due: an overflow merges once, the lowest level.
	overflow, err := m.BuildOverflowStep(ctx, id, "base", settings)
	if err != nil || f.calls() != 2 || len(overflow.Manifest.Folds) != 2 || overflow.Manifest.Folds[0] != merged.Manifest.Folds[0] {
		t.Fatalf("overflow: calls=%d folds=%v err=%v", f.calls(), overflow.Manifest.Folds, err)
	}
	checkLayout(t, s, overflow.Manifest, historyIDs(t, s.Store, id))
}

// Fan-in changes while the conversation grows: records prepared under
// another fan-in are reused or waited for, and growth never stalls.
func TestFanInChangesWhileGrowing(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	settings := residentSettings()
	var through int64
	for r, k := range []int{8, 8, 8, 8, 4, 4, 2, 2, 16, 16, 4, 4} {
		settings.MergeFanIn = k
		appendExchanges(t, s.Store, id, 10)
		built, calls := round(t, m, s.Store, id, settings, f)
		if calls > 3 {
			t.Fatalf("round %d: the step made %d calls after preparation", r, calls)
		}
		if built.Manifest.SummaryThrough <= through {
			t.Fatalf("round %d: the boundary did not advance", r)
		}
		through = built.Manifest.SummaryThrough
	}
	if _, err := m.BuildStep(ctx, id, "base", settings); err != nil {
		t.Fatal(err)
	}
}

// The usage anchor holds only for the same folds; a byte estimate counts
// text at three bytes a token but media allowances in full.
func TestResidentEstimateUnits(t *testing.T) {
	last := Manifest{Folds: []int64{1, 2}, SummaryThrough: 9, BuiltNS: 1, HistoryIDs: []int64{10}, Budget: Budget{ByteInputTokens: 100}}
	usage := store.ModelUsage{Model: "m", PromptTokens: 50, StartedNS: 2}
	active := []store.Message{{ID: 10}}
	if _, basis := inputEstimate(last, usage, "m", summary{Through: 9}, []int64{1, 2}, active, 120); basis != "usage" {
		t.Fatal("same folds lost the anchor")
	}
	if _, basis := inputEstimate(last, usage, "m", summary{Through: 9}, []int64{3}, active, 120); basis != "bytes" {
		t.Fatal("anchored across changed folds")
	}

	ctx := context.Background()
	s, id, _ := residentStore(t, 12)
	m, _ := manager(t, s, func(context.Context, string) (string, error) { t.Fatal("folded text that fits"); return "", nil }, testConfig())
	settings := residentSettings()
	settings.BudgetTokens = 20000
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil || built.Manifest.Budget.ByteInputTokens <= built.Manifest.Budget.InputLimit {
		t.Fatalf("bytes=%d err=%v", built.Manifest.Budget.ByteInputTokens, err)
	}

	s, id, _ = residentStore(t, 0)
	image := json.RawMessage(`[{"mimeType":"image/png","data":"iVBORw0KGgo="},{"mimeType":"image/png","data":"iVBORw0KGgo="}]`)
	if _, err = s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "look", Images: image, Source: store.Source{Kind: "owner"}}}); err != nil {
		t.Fatal(err)
	}
	cfg := residentConfig()
	cfg.ImageTokens = 4000
	m, err = New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, s, func(context.Context, string) (string, error) { return "I folded this.", nil }, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.BuildStep(ctx, id, "base", settings); !errors.Is(err, ErrBudget) || !strings.Contains(err.Error(), "of 7700 tokens") {
		t.Fatalf("two 4000-token images fit 7700 tokens: %v", err)
	}
	cfg.ImageTokens = 1000
	if m, err = New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, s, nil, cfg); err != nil {
		t.Fatal(err)
	}
	built, err = m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	b := built.Manifest.Budget
	if b.MediaTokens != 2000 || b.Level() != (b.EstimatedInputTokens-2000)/3+2000 {
		t.Fatalf("budget %+v", b)
	}
	if (Budget{EstimatedInputTokens: 900, EstimateBasis: "bytes"}).Level() != 300 {
		t.Fatal("an ordinary byte estimate changed")
	}
}

// An overflow after normal progress applies only the normal plan: the
// higher levels stay as a step at the budget would leave them. With
// nothing left to fold, an overflow merges one run once.
func TestOverflowKeepsHigherLevels(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	settings := residentSettings()
	for range 12 {
		appendExchanges(t, s.Store, id, 10)
		round(t, m, s.Store, id, settings, f)
	}
	appendExchanges(t, s.Store, id, 10)
	normal, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	before := f.calls()
	overflow, err := m.BuildOverflowStep(ctx, id, "base", settings)
	if err != nil || f.calls() != before || !reflect.DeepEqual(overflow.Manifest.Folds, normal.Manifest.Folds) {
		t.Fatalf("overflow folds %v, normal %v, calls %d (%v)", overflow.Manifest.Folds, normal.Manifest.Folds, f.calls()-before, err)
	}
	if err = s.PutStates(ctx, overflow.Accept); err != nil {
		t.Fatal(err)
	}
	again, err := m.BuildOverflowStep(ctx, id, "base", settings)
	if err != nil || f.calls() != before+1 || len(again.Manifest.Folds) >= len(overflow.Manifest.Folds) {
		t.Fatalf("second overflow: calls %d, folds %v from %v (%v)", f.calls()-before, again.Manifest.Folds, overflow.Manifest.Folds, err)
	}
	kept := map[int64]bool{}
	for _, id := range overflow.Manifest.Folds {
		kept[id] = true
	}
	added := 0
	for _, id := range again.Manifest.Folds {
		if !kept[id] {
			added++
		}
	}
	if added != 1 {
		t.Fatalf("second overflow wrote %d visible records", added)
	}
}

// Tool-heavy runs: the step folds at the budget, so the accepted context
// stays within it, no build fails, and the prefix changes in chunks rather
// than on every step.
func TestToolHeavyRunsKeepTheBudget(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.ResidentSettings{BudgetTokens: 30000, TailTokens: 24000, SegmentTokens: 16000, FoldTokens: 2000}
	cfg := Config{ContextTokens: 60000, ReservedOutputTokens: 8000, SafetyTokens: 2000, PromptVersion: "test-v1"}
	f := &fakeFolds{}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, db, f.summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	builds, changes, last := 0, 0, ""
	build := func() {
		t.Helper()
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatalf("build %d: %v", builds, err)
		}
		builds++
		if level := built.Manifest.Budget.Level(); level > settings.BudgetTokens {
			t.Fatalf("build %d admitted %d tokens, budget %d", builds, level, settings.BudgetTokens)
		}
		if now := fmt.Sprint(built.Manifest.Folds); now != last {
			changes, last = changes+1, now
		}
		if err = db.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
	}
	for run := range 20 {
		if _, err = db.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: fmt.Sprintf("request %d", run), Source: store.Source{Kind: "owner"}}}); err != nil {
			t.Fatal(err)
		}
		for step := range 15 {
			build()
			call := fmt.Sprintf("c%d-%d", run, step)
			if _, err = db.AppendBatch(ctx, id, []store.Message{
				{Role: "assistant", Text: "Next I check this."},
				{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"run()"}`},
				{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: strings.Repeat("o", 8000)},
			}); err != nil {
				t.Fatal(err)
			}
		}
		build()
		if _, err = db.AppendBatch(ctx, id, []store.Message{{Role: "assistant", Text: "Done."}}); err != nil {
			t.Fatal(err)
		}
		if _, err = m.Prepare(ctx, id, settings, 1, 4); err != nil {
			t.Fatal(err)
		}
	}
	if changes == 0 || changes > builds/4 {
		t.Fatalf("the fold list changed on %d of %d builds", changes, builds)
	}
}

// A 40 KB owner paste fits a 40,000-token window; once later turns push it
// out of the tail it folds like any exchange, and the original stays.
func TestLargeOwnerPasteFoldsLater(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	paste := "paste " + strings.Repeat("p", 40000)
	ids, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: paste, Source: store.Source{Kind: "owner"}}, {Role: "assistant", Text: "Received."}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFolds{}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, s, f.summarize, Config{ContextTokens: 40000, PromptVersion: "test-v1"})
	if err != nil {
		t.Fatal(err)
	}
	settings := store.DefaultResidentSettings()
	for i := 0; ; i++ {
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		if err = s.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
		if built.Manifest.SummaryThrough >= ids[1] {
			break
		}
		if i == 40 {
			t.Fatal("the paste never folded")
		}
		appendExchanges(t, s.Store, id, 2)
	}
	if original, err := s.ConversationMessage(ctx, id, ids[0]); err != nil || original.Text != paste {
		t.Fatalf("original changed: %v", err)
	}
}

// A fold the request does not need fails nothing: the request is sent as
// it fits. Over the input limit or cancelled, the failure stands.
func TestSoftFoldFailureSendsFittingRequest(t *testing.T) {
	ctx := context.Background()
	failure := &SummaryFailure{Class: "provider", Err: errors.New("provider failed")}
	s, id, _ := residentStore(t, 12)
	m, _ := manager(t, s, func(context.Context, string) (string, error) { return "", failure }, testConfig())
	built, err := m.BuildStep(ctx, id, "base", residentSettings())
	if err != nil || len(built.Manifest.Folds) != 0 || built.Manifest.Budget.Level() < residentSettings().BudgetTokens {
		t.Fatalf("folds=%v level=%d err=%v", built.Manifest.Folds, built.Manifest.Budget.Level(), err)
	}
	if _, err = residentManager(t, s, func(context.Context, string) (string, error) { return "", failure }).BuildStep(ctx, id, "base", residentSettings()); !errors.Is(err, failure) {
		t.Fatalf("over the input limit: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	m, _ = manager(t, s, func(context.Context, string) (string, error) { cancel(); return "", context.Canceled }, testConfig())
	if _, err = m.BuildStep(cancelled, id, "base", residentSettings()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

type refusedFoldStore struct{ *meteredStore }

func (refusedFoldStore) AddFold(context.Context, store.SummaryRecord, int64) (store.SummaryRecord, error) {
	return store.SummaryRecord{}, store.ErrInvalidState
}

func TestSoftFoldPropagatesWriteRefusal(t *testing.T) {
	s, id, _ := residentStore(t, 12)
	m, _ := manager(t, refusedFoldStore{s}, func(context.Context, string) (string, error) { return "I took notes.", nil }, testConfig())
	if _, err := m.BuildStep(t.Context(), id, "base", residentSettings()); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("fold write refusal: %v", err)
	}
}
