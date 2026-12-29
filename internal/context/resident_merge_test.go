package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

// countingStore records what a build reads: per-record lookups, the fold
// tree, metric walks and the raw rows it renders.
type countingStore struct {
	*meteredStore
	summaries, foldAts, trees, treeRows int
	afters, walks                       []int64
	walked                              int
	ranged                              []int64
}

func (s *countingStore) reset() {
	s.summaries, s.foldAts, s.trees, s.treeRows, s.afters, s.walks, s.walked, s.ranged = 0, 0, 0, 0, nil, nil, 0, nil
	s.full, s.froms = 0, nil
}

func (s *countingStore) Summary(ctx context.Context, id int64) (store.SummaryRecord, error) {
	s.summaries++
	return s.Store.Summary(ctx, id)
}
func (s *countingStore) FoldAt(ctx context.Context, conversation string, level int, from int64) (store.SummaryRecord, error) {
	s.foldAts++
	return s.Store.FoldAt(ctx, conversation, level, from)
}
func (s *countingStore) ResidentFolds(ctx context.Context, conversation string) ([]store.SummaryRecord, error) {
	s.trees++
	return s.Store.ResidentFolds(ctx, conversation)
}
func (s *countingStore) ResidentFoldsAfter(ctx context.Context, conversation string, after int64) ([]store.SummaryRecord, error) {
	s.afters = append(s.afters, after)
	folds, err := s.Store.ResidentFoldsAfter(ctx, conversation, after)
	s.treeRows += len(folds)
	return folds, err
}
func (s *countingStore) WalkResidentHistory(ctx context.Context, conversation string, first int64, visit func([]store.Message) error) error {
	s.walks = append(s.walks, first)
	return s.Store.WalkResidentHistory(ctx, conversation, first, func(rows []store.Message) error {
		s.walked += len(rows)
		return visit(rows)
	})
}
func (s *countingStore) TimedRangeWithout(ctx context.Context, conversation string, first, last int64, without []int64) ([]store.Message, error) {
	rows, err := s.Store.TimedRangeWithout(ctx, conversation, first, last, without)
	for _, msg := range rows {
		s.ranged = append(s.ranged, msg.ID)
	}
	return rows, err
}
func (s *countingStore) TimedRange(ctx context.Context, conversation string, first, last int64) ([]store.Message, error) {
	rows, err := s.Store.TimedRange(ctx, conversation, first, last)
	for _, msg := range rows {
		s.ranged = append(s.ranged, msg.ID)
	}
	return rows, err
}

// fakeFolds is a summarizer that numbers its folds and merges.
type fakeFolds struct {
	mu            sync.Mutex
	folds, merges int
	lastMerge     string
	mergePrompts  []string
}

func (f *fakeFolds) summarize(_ context.Context, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(prompt, "Merge your own consecutive folds") {
		f.merges++
		f.lastMerge = prompt
		f.mergePrompts = append(f.mergePrompts, prompt)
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

// records returns every stored fold record of the conversation.
func records(t *testing.T, s *store.Store, id string) []store.SummaryRecord {
	t.Helper()
	all, err := s.ResidentFolds(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return all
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

// checkStep requires what every accepted Resident step keeps: folds and raw
// rows cover the history once, the history renders each selected fold as a
// [host memory] notice and its quoted memory where its range falls among the
// raw rows, SummaryThrough is the last fold's end, the current request is
// raw, and the estimate stays within the soft budget's 35% grace and the
// provider's input limit.
func checkStep(t *testing.T, s *store.Store, built Assembly, settings store.ResidentSettings, request int64) {
	t.Helper()
	ctx := context.Background()
	checkLayout(t, &meteredStore{Store: s}, built.Manifest, historyIDs(t, s, conversationOf(t, built)))
	var raw []int64
	var last int64
	folds := built.Manifest.Folds
	h := built.History
	for i := 0; i < len(h); i++ {
		msg := h[i]
		if msg.ID != 0 {
			if msg.ID <= last {
				t.Fatalf("raw [m%d] out of order after [m%d]", msg.ID, last)
			}
			raw, last = append(raw, msg.ID), msg.ID
			continue
		}
		if len(folds) == 0 || i+1 == len(h) {
			t.Fatalf("synthetic row %d without a selected fold: %q", i, msg.Text)
		}
		f, err := s.Summary(ctx, folds[0])
		if err != nil {
			t.Fatal(err)
		}
		folds = folds[1:]
		memory := h[i+1]
		quoted, _ := json.Marshal(f.Text)
		if msg.Role != "user" || !strings.HasPrefix(msg.Text, fmt.Sprintf("[host memory] Fold [F%d] (level L%d)", f.ID, f.Level)) ||
			memory.Role != "assistant" || memory.ID != 0 || !strings.HasPrefix(memory.Text, fmt.Sprintf("[F%d] (L%d) [m%d] to [m%d], quoted:\n", f.ID, f.Level, f.FromID, f.ThroughID)) || !strings.HasSuffix(memory.Text, string(quoted)) ||
			msg.ProviderData != nil || memory.ProviderData != nil || msg.ToolCallID != "" || memory.ToolCallID != "" || msg.Source != (store.Source{}) {
			t.Fatalf("fold %d renders as %q / %q", f.ID, msg.Text, memory.Text)
		}
		if f.FromID <= last {
			t.Fatalf("fold %d from [m%d] after [m%d]", f.ID, f.FromID, last)
		}
		last = f.ThroughID
		i++
	}
	if len(folds) != 0 || !slices.Equal(raw, built.Manifest.HistoryIDs) {
		t.Fatalf("history raw %v and %d unrendered folds, manifest raw %v", raw, len(folds), built.Manifest.HistoryIDs)
	}
	var through int64
	if n := len(built.Manifest.Folds); n > 0 {
		f, _ := s.Summary(ctx, built.Manifest.Folds[n-1])
		through = f.ThroughID
	}
	if built.Manifest.SummaryThrough != through {
		t.Fatalf("SummaryThrough [m%d], last fold ends at [m%d]", built.Manifest.SummaryThrough, through)
	}
	if request != 0 && !slices.Contains(built.Manifest.HistoryIDs, request) {
		t.Fatalf("current request [m%d] not raw", request)
	}
	b := built.Manifest.Budget
	if b.Level() > b.InputLimit || b.Level() > settings.BudgetTokens+settings.BudgetTokens*35/100 {
		t.Fatalf("estimate %d over the input limit %d or the budget %d with grace", b.Level(), b.InputLimit, settings.BudgetTokens)
	}
}

// conversationOf reads the conversation ID from the Accept key.
func conversationOf(t *testing.T, a Assembly) string {
	t.Helper()
	for key := range a.Accept {
		if id, ok := strings.CutPrefix(key, "context:projection:"); ok {
			return id
		}
	}
	t.Fatal("assembly without a projection")
	return ""
}

// lastRequest is the newest owner message.
func lastRequest(t *testing.T, s *store.Store, id string) int64 {
	t.Helper()
	rows, err := s.TimedMessagesFrom(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Role == "user" && rows[i].Source.Kind == "owner" {
			return rows[i].ID
		}
	}
	return 0
}

// opening returns the conversation's opening record: the one level 1 record
// that starts at the first message and covers only the protected head. It
// keeps the archive continuous, is written once, and is never selected or
// merged.
func opening(t *testing.T, s *store.Store, id string, built Assembly) (store.SummaryRecord, bool) {
	t.Helper()
	first := historyIDs(t, s, id)[0]
	var found []store.SummaryRecord
	for _, r := range records(t, s, id) {
		if r.FromID == first {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return store.SummaryRecord{}, false
	}
	r := found[0]
	if len(found) != 1 || r.Level != 1 || slices.Contains(built.Manifest.Folds, r.ID) {
		t.Fatalf("opening records %+v, selected %v", found, built.Manifest.Folds)
	}
	if built.Manifest.Resolution != nil && built.Manifest.Resolution.Head != 0 && r.ThroughID != built.Manifest.Resolution.Head {
		t.Fatalf("opening %+v does not end at the head [m%d]", r, built.Manifest.Resolution.Head)
	}
	for _, o := range records(t, s, id) {
		if o.Level > 1 && o.FromID <= r.ThroughID {
			t.Fatalf("record %+v merges the opening %+v", o, r)
		}
	}
	return r, true
}

// round prepares in the background, builds a step and accepts it, and
// returns it with the summarizer calls the build itself made.
func round(t *testing.T, m *Manager, s *store.Store, id string, settings store.ResidentSettings, f *fakeFolds) (Assembly, int) {
	t.Helper()
	ctx := context.Background()
	if _, err := m.Prepare(ctx, id, settings, 1, 1000); err != nil {
		t.Fatal(err)
	}
	before, stored := f.calls(), len(records(t, s, id))
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if made := len(records(t, s, id)) - stored; made != f.calls()-before {
		t.Fatalf("the step made %d calls for %d new records", f.calls()-before, made)
	}
	if err = s.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	checkStep(t, s, built, settings, lastRequest(t, s, id))
	return built, f.calls() - before
}

// Growth far past the R1 wedge (103 L1 records): every step stays within the
// budget's grace and the input limit, a step's summarizer calls each store a
// new record, warm steps read only new rows, the fold tree and the raw rows
// they render, and a restart scans the source once and keeps the accepted
// layout without a call.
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
	open := func() (*countingStore, *Manager) {
		counted := &countingStore{meteredStore: &meteredStore{Store: db}}
		m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, counted, f.summarize, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return counted, m
	}
	counted, m := open()
	var accepted Assembly
	var high int64
	known := 0
	for r := range 28 {
		if r == 14 {
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err = store.Open(path); err != nil {
				t.Fatal(err)
			}
			counted, m = open()
			counted.reset()
			before := f.calls()
			again, err := m.BuildStep(ctx, id, "base", settings)
			if err != nil || f.calls() != before {
				t.Fatalf("restart build: calls=%d err=%v", f.calls()-before, err)
			}
			all := historyIDs(t, db, id)
			if !slices.Equal(counted.walks, []int64{0}) || counted.walked != len(all) {
				t.Fatalf("restart scanned from %v, %d of %d rows", counted.walks, counted.walked, len(all))
			}
			if !slices.Equal(again.Manifest.Folds, accepted.Manifest.Folds) || !slices.Equal(again.Manifest.HistoryIDs, accepted.Manifest.HistoryIDs) {
				t.Fatalf("restart changed the layout: folds %v raw %v, accepted %v raw %v", again.Manifest.Folds, again.Manifest.HistoryIDs, accepted.Manifest.Folds, accepted.Manifest.HistoryIDs)
			}
		}
		appendExchanges(t, db, id, 10)
		all := historyIDs(t, db, id)
		counted.reset()
		if _, err := m.Prepare(ctx, id, settings, 1, 1000); err != nil {
			t.Fatal(err)
		}
		walks, walked := counted.walks, counted.walked
		counted.reset()
		before, stored := f.calls(), len(records(t, db, id))
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatalf("round %d: %v", r, err)
		}
		walks, walked = append(walks, counted.walks...), walked+counted.walked
		calls := f.calls() - before
		if made := len(records(t, db, id)) - stored; made != calls {
			t.Fatalf("round %d: %d calls stored %d records", r, calls, made)
		}
		if calls > 3 {
			t.Fatalf("round %d: the step made %d summarizer calls after preparation", r, calls)
		}
		// Cold, the metrics scan the whole source once; warm, only new rows.
		fresh := 0
		for _, msgID := range all {
			if msgID > high {
				fresh++
			}
		}
		if r == 0 && (!slices.Equal(walks[:1], []int64{0}) || walked != len(all)) || r > 0 && walked != fresh {
			t.Fatalf("round %d: walks from %v read %d rows, %d new of %d", r, walks, walked, fresh, len(all))
		}
		for _, first := range walks {
			if r > 0 && first <= high {
				t.Fatalf("round %d: a warm walk starts at [m%d], at or before the last seen [m%d]", r, first, high)
			}
		}
		// The fold tree is read from the newest record already seen; the
		// whole tree and history after it only when the step produces.
		production := counted.foldAts > 0 || calls > 0
		if counted.full != 0 || !production && (!slices.Equal(counted.ranged, built.Manifest.HistoryIDs) || counted.summaries > len(built.Manifest.Folds)) ||
			len(counted.afters) != 1 || r > 0 && counted.treeRows > stored-known || !production && (len(counted.froms) != 0 || counted.trees != 0) {
			t.Fatalf("round %d: full=%d rendered %d rows for %d raw, %d record reads for %d folds, tree reads after %v returned %d of %d new, %d whole-tree reads, history reads from %v",
				r, counted.full, len(counted.ranged), len(built.Manifest.HistoryIDs), counted.summaries, len(built.Manifest.Folds), counted.afters, counted.treeRows, stored-known, counted.trees, counted.froms)
		}
		if err = db.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
		checkStep(t, db, built, settings, lastRequest(t, db, id))
		accepted, high, known = built, all[len(all)-1], len(records(t, db, id))
	}
	l1 := 0
	for _, r := range records(t, db, id) {
		if r.Level == 1 {
			l1++
		}
	}
	shown := levels(t, db, accepted.Manifest.Folds)
	top := 0
	for level := range shown {
		top = max(top, level)
	}
	t.Logf("%d L1 records, visible levels %v", l1, shown)
	if l1 <= 103 || top < 2 {
		t.Fatalf("%d L1 records, visible levels %v", l1, shown)
	}
	// A merge reads the sources one level below its children: an L2 the
	// messages, higher levels the grandchildren with their headers (ranges,
	// dates, writing model) and text.
	var fromMessages, fromFolds int
	for _, prompt := range f.mergePrompts {
		transcript, folds := strings.Contains(prompt, "<<<TRANSCRIPT "), strings.Contains(prompt, "<<<FOLDS ")
		switch {
		case transcript && !folds && strings.Contains(prompt, "request ") && strings.Contains(prompt, "answer "):
			fromMessages++
		case folds && !transcript && strings.Contains(prompt, ", written by fake/model-a): [m") && strings.Contains(prompt, " (UTC") && (strings.Contains(prompt, "\nI merged part ") || strings.Contains(prompt, "\nI did part ")):
			fromFolds++
		default:
			t.Fatalf("merge prompt:\n%s", prompt)
		}
	}
	if fromMessages == 0 || fromFolds == 0 {
		t.Fatalf("%d merges from messages, %d from folds", fromMessages, fromFolds)
	}
	if _, ok := opening(t, db, id, accepted); !ok {
		t.Fatal("production wrote no opening record")
	}
	// A broken accepted layout is refused, not repaired.
	folds, raw := accepted.Manifest.Folds, accepted.Manifest.HistoryIDs
	for name, broken := range map[string]Manifest{
		"fold gap":   {Folds: slices.Delete(slices.Clone(folds), 1, 2), HistoryIDs: raw},
		"raw gap":    {Folds: folds, HistoryIDs: raw[1:]},
		"fold order": {Folds: append([]int64{folds[1], folds[0]}, folds[2:]...), HistoryIDs: raw},
	} {
		broken.SummaryThrough, broken.Resolution = accepted.Manifest.SummaryThrough, accepted.Manifest.Resolution
		data, _ := json.Marshal(projection{Manifest: broken})
		if err = db.PutState(ctx, "context:projection:"+id, data); err != nil {
			t.Fatal(err)
		}
		if _, err = m.BuildStep(ctx, id, "base", settings); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Preparation is background work: it writes records only, at most maxCalls
// per pass, never over the protected head, the newest group or the current
// request, never while the Resident is not On at its epoch, and nothing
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
	// The first request is the whole head, kept apart in the opening record;
	// the last answer and the current request are the newest groups.
	first, ok := opening(t, s.Store, id, Assembly{})
	if !ok || first.ThroughID != ids[0] {
		t.Fatalf("opening %+v", first)
	}
	for _, r := range records(t, s.Store, id) {
		if r.ID != first.ID && r.FromID <= ids[0] || r.ThroughID >= ids[len(ids)-2] {
			t.Fatalf("record %d covers [m%d] to [m%d], head [m%d], newest [m%d]", r.ID, r.FromID, r.ThroughID, ids[0], ids[len(ids)-2])
		}
	}

	if err := s.TransitionResident(ctx, id, 1, store.ResidentOn, store.ResidentStopping); err != nil {
		t.Fatal(err)
	}
	appendExchanges(t, s.Store, id, 6)
	before := f.calls()
	if _, err := m.Prepare(ctx, id, settings, 1, 100); !errors.Is(err, store.ErrInvalidState) || f.calls() != before {
		t.Fatalf("Prepare while stopping: calls=%d err=%v", f.calls()-before, err)
	}

	s2, id2, _ := residentStore(t, 12)
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	m2 := residentManager(t, s2, func(context.Context, string) (string, error) { cancel(); return "I folded this.", nil })
	if calls, err := m2.Prepare(cancelled, id2, settings, 1, 100); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if stored := records(t, s2.Store, id2); len(stored) != 0 {
		t.Fatalf("cancelled preparation stored %d records", len(stored))
	}
}

// The head (up to min(4000, TailTokens) tokens of whole groups), the newest
// groups within TailTokens and the current request render raw, and no
// record, prepared or written by the step, covers them except the opening
// record, which is never selected. The settings are small but realistic for
// a 32,000-token window: a fold call must fit the author's system text, the
// opening and a segment of at least four messages.
func TestHeadTailAndRequestStayRaw(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	owner := store.Source{Kind: "owner"}
	small, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "hello", Source: owner}, {Role: "assistant", Text: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	var big []int64
	exchange := func(i int) {
		ids, err := s.AppendBatch(ctx, id, []store.Message{
			{Role: "user", Text: fmt.Sprintf("request %d ", i) + strings.Repeat("q", 2400), Source: owner},
			{Role: "assistant", Text: fmt.Sprintf("answer %d ", i) + strings.Repeat("a", 2400)},
		})
		if err != nil {
			t.Fatal(err)
		}
		big = append(big, ids...)
	}
	for i := range 16 {
		exchange(i)
	}
	tail, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "current request", Source: owner}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFolds{}
	cfg := Config{ContextTokens: 32000, ReservedOutputTokens: 2000, SafetyTokens: 1000, PromptVersion: "test-v1"}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, s, f.summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.ResidentSettings{BudgetTokens: 20000, TailTokens: 3000, SegmentTokens: 3000, FoldTokens: 2000, FoldTargetTokens: 1000, MergeFanIn: 6}
	for _, prepare := range []bool{false, true} {
		if prepare {
			for i := range 6 {
				exchange(16 + i)
			}
			if tail, err = s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "newer request", Source: owner}}); err != nil {
				t.Fatal(err)
			}
			if _, err = m.Prepare(ctx, id, settings, 1, 100); err != nil {
				t.Fatal(err)
			}
		}
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatal(err)
		}
		if len(built.Manifest.Folds) == 0 {
			t.Fatal("fixture fits without folds")
		}
		checkStep(t, s.Store, built, settings, tail[0])
		// About 820 tokens a big row: the head holds three after the small exchange.
		head := built.Manifest.Resolution.Head
		if head < small[1] || head >= big[3] {
			t.Fatalf("head ends at [m%d], small exchange ends at [m%d], fourth big row [m%d]", head, small[1], big[3])
		}
		all := historyIDs(t, s.Store, id)
		protected := []int64{all[len(all)-2], tail[0]}
		for _, msgID := range all {
			if msgID <= head {
				protected = append(protected, msgID)
			}
		}
		first, _ := opening(t, s.Store, id, built)
		for _, p := range protected {
			if !slices.Contains(built.Manifest.HistoryIDs, p) {
				t.Fatalf("protected [m%d] not raw in %v", p, built.Manifest.HistoryIDs)
			}
			for _, r := range records(t, s.Store, id) {
				if r.ID != first.ID && r.FromID <= p && p <= r.ThroughID {
					t.Fatalf("record %d covers protected [m%d]", r.ID, p)
				}
			}
		}
		if err = s.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
	}
}

// A preparation call that returns after the step wrote and accepted the
// same start keeps the step's record, and both go on from it.
func TestLatePreparationKeepsTheFirstRecord(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 12)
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
	stored := records(t, s.Store, id)
	if len(stored) == 0 {
		t.Fatal("no record")
	}
	for _, r := range stored {
		if r.Text == "I am late." {
			t.Fatalf("the late record %+v replaced the step's", r)
		}
	}
	again, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutStates(ctx, again.Accept); err != nil {
		t.Fatal(err)
	}
	checkStep(t, s.Store, again, settings, lastRequest(t, s.Store, id))
}

// smallFolds is a Resident of eight 600-token exchanges, each with its own
// L1 record, then a current request of about 3000 tokens: raw it does not
// fit the budget, with the stored folds it does. Under residentSettings the
// first exchange is in the protected head, as after a change of TailTokens,
// so its record cannot be selected.
func smallFolds(t *testing.T) (*meteredStore, string, []store.SummaryRecord, int64) {
	t.Helper()
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	var folds []store.SummaryRecord
	for i := range 8 {
		ids, err := s.AppendBatch(ctx, id, []store.Message{
			{Role: "user", Text: fmt.Sprintf("small request %d ", i) + strings.Repeat("q", 900), Source: store.Source{Kind: "owner"}},
			{Role: "assistant", Text: fmt.Sprintf("small answer %d ", i) + strings.Repeat("a", 900)},
		})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: ids[0], ThroughID: ids[1], Text: fmt.Sprintf("I answered %d.", i), Model: "fake/model-a", CreatedNS: 1, Level: 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		folds = append(folds, r)
	}
	request, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "current " + strings.Repeat("q", 9000), Source: store.Source{Kind: "owner"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s, id, folds, request[0]
}

// With stored folds that make the request fit, a step selects among them
// and merges nothing. Overflows then shrink the accepted request strictly,
// each with at most one new record besides the one-time opening record:
// first by selecting more stored folds, then by merging two or three
// consecutive records (fan-in 3) from their sources one level down.
// A merge-only step keeps the raw rows. When nothing can shrink, the
// overflow fails and the accepted projection stays.
func TestOverflowShrinksStrictlyAndMergesOnlyUnderPressure(t *testing.T) {
	ctx := context.Background()
	s, id, folds, request := smallFolds(t)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	settings := residentSettings()
	settings.MergeFanIn = 3
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil || f.calls() != 0 || len(built.Manifest.Folds) == 0 {
		t.Fatalf("calls=%d folds=%v err=%v", f.calls(), built.Manifest.Folds, err)
	}
	checkStep(t, s.Store, built, settings, request)
	if level := built.Manifest.Budget.Level(); level > settings.BudgetTokens {
		t.Fatalf("a fitting cut exists, the step took %d of %d tokens", level, settings.BudgetTokens)
	}
	if err = s.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	children := map[int64]store.SummaryRecord{}
	for _, r := range folds {
		children[r.ID] = r
	}
	accepted, merged, openings := built, false, 0
	for step := 0; ; step++ {
		before, stored := f.calls(), records(t, s.Store, id)
		overflow, err := m.BuildOverflowStep(ctx, id, "base", settings, accepted.Manifest.Resolution.Tokens)
		if errors.Is(err, ErrBudget) {
			if data, _ := s.GetState(ctx, "context:projection:"+id); !reflect.DeepEqual(json.RawMessage(data), accepted.Accept["context:projection:"+id]) {
				t.Fatal("a failed overflow changed the accepted projection")
			}
			break
		}
		if err != nil || step == 20 {
			t.Fatalf("overflow %d: %v", step, err)
		}
		checkStep(t, s.Store, overflow, settings, request)
		now := records(t, s.Store, id)
		var added []store.SummaryRecord
		calls := f.calls() - before
		for _, r := range now {
			if !slices.ContainsFunc(stored, func(o store.SummaryRecord) bool { return o.ID == r.ID }) {
				added = append(added, r)
			}
		}
		// The opening record is written once, when production first starts.
		if first, ok := opening(t, s.Store, id, overflow); ok && slices.ContainsFunc(added, func(r store.SummaryRecord) bool { return r.ID == first.ID }) {
			if openings++; openings > 1 {
				t.Fatal("the opening record was written twice")
			}
			added = slices.DeleteFunc(added, func(r store.SummaryRecord) bool { return r.ID == first.ID })
			calls--
		}
		// Every other call stores a record the step uses; one suffices to shrink.
		if len(added) != calls || len(added) > 1 || len(added) == 1 && !slices.Contains(overflow.Manifest.Folds, added[0].ID) {
			t.Fatalf("overflow %d: %d calls, new records %+v, selected %v", step, calls, added, overflow.Manifest.Folds)
		}
		if overflow.Manifest.Budget.Level() >= accepted.Manifest.Budget.Level() {
			t.Fatalf("overflow %d: %d tokens, accepted %d", step, overflow.Manifest.Budget.Level(), accepted.Manifest.Budget.Level())
		}
		if len(added) == 1 {
			r := added[0]
			var covered []store.SummaryRecord
			for _, c := range children {
				if r.FromID <= c.FromID && c.ThroughID <= r.ThroughID && c.Level == r.Level-1 {
					covered = append(covered, c)
				}
			}
			if r.Level < 2 || len(covered) < 2 || len(covered) > settings.FanIn() {
				t.Fatalf("overflow %d wrote %+v over %d children", step, r, len(covered))
			}
			// The merge reads the sources one level below its children: the
			// messages for an L2, the grandchildren's text above.
			for _, c := range covered {
				if strings.Contains(f.lastMerge, c.Text+"\n") {
					t.Fatalf("merge prompt quotes child %d instead of its sources:\n%s", c.ID, f.lastMerge)
				}
				for i, l1 := range folds {
					if c.FromID > l1.FromID || l1.ThroughID > c.ThroughID {
						continue
					}
					source := fmt.Sprintf("small request %d ", i)
					if r.Level > 2 {
						source = ""
						for _, g := range children {
							if g.Level == r.Level-2 && c.FromID <= g.FromID && g.ThroughID <= c.ThroughID && g.FromID <= l1.FromID && l1.ThroughID <= g.ThroughID {
								source = g.Text
							}
						}
					}
					if source == "" || !strings.Contains(f.lastMerge, source) {
						t.Fatalf("merge prompt lacks source %q of child %d:\n%s", source, c.ID, f.lastMerge)
					}
				}
			}
			if !merged && r.FromID != folds[1].FromID {
				t.Fatalf("the first merge %+v is not the oldest two selectable L1 records", r)
			}
			if !slices.Equal(overflow.Manifest.HistoryIDs, accepted.Manifest.HistoryIDs) {
				t.Fatalf("a merge-only step changed the raw rows from %v to %v", accepted.Manifest.HistoryIDs, overflow.Manifest.HistoryIDs)
			}
			children[r.ID], merged = r, true
		}
		if err = s.PutStates(ctx, overflow.Accept); err != nil {
			t.Fatal(err)
		}
		accepted = overflow
	}
	t.Logf("%d records, %d merges, final folds %v", len(records(t, s.Store, id)), f.merges, accepted.Manifest.Folds)
	if !merged {
		t.Fatal("no overflow merged")
	}
}

// Fan-in changes while the conversation grows: every round adds more than
// the budget holds, so the last selected fold moves forward and the step
// stays within its limits whatever fan-in prepared the records.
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
			t.Fatalf("round %d: the last fold ends at [m%d], before at [m%d]", r, built.Manifest.SummaryThrough, through)
		}
		through = built.Manifest.SummaryThrough
	}
	if _, err := m.BuildStep(ctx, id, "base", settings); err != nil {
		t.Fatal(err)
	}
}

// The usage anchor holds only for the same folds and a raw prefix; a byte
// estimate counts text at three bytes a token but media allowances in full.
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
	if _, basis := inputEstimate(last, usage, "m", summary{Through: 9}, []int64{1, 2}, []store.Message{{ID: 11}}, 120); basis != "bytes" {
		t.Fatal("anchored across changed raw rows")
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
	if _, err = m.BuildStep(ctx, id, "base", settings); !errors.Is(err, ErrBudget) {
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

// Tool-heavy runs: each step adds about 2,700 tokens of tool output. Every
// build stays within the input limit and the budget's grace. How often the
// selection changes depends on the room the budget leaves: a 30,000-token
// budget has about 4,500 tokens between 85% and 100%, under two steps, so
// it can need a change on consecutive steps. Only a larger window has
// room for long stretches of unchanged history. At either size a rebuild
// with no new messages must keep the same cut.
func TestToolHeavyRunsKeepTheBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings store.ResidentSettings
		cfg      Config
		runs     int
		most     func(builds int) int
	}{
		{"30k", store.ResidentSettings{BudgetTokens: 30000, TailTokens: 8000, SegmentTokens: 5000, FoldTokens: 2000},
			Config{ContextTokens: 60000, ReservedOutputTokens: 8000, SafetyTokens: 2000, PromptVersion: "test-v1"}, 20,
			nil},
		{"400k", store.ResidentSettings{BudgetTokens: 360000, TailTokens: 24000, SegmentTokens: 16000, FoldTokens: 2000},
			Config{ContextTokens: 400000, ReservedOutputTokens: 16384, SafetyTokens: 4000, PromptVersion: "test-v1"}, 20,
			func(builds int) int { return builds / 10 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			f := &fakeFolds{}
			m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, db, f.summarize, tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			builds, changes, over, folded, last := 0, 0, 0, 0, ""
			var request int64
			build := func() {
				t.Helper()
				built, err := m.BuildStep(ctx, id, "base", tc.settings)
				if err != nil {
					t.Fatalf("build %d: %v", builds, err)
				}
				builds++
				checkStep(t, db, built, tc.settings, request)
				if built.Manifest.Budget.Level() > tc.settings.BudgetTokens {
					over++
				}
				if len(built.Manifest.Folds) > 0 {
					folded++
				}
				if now := fmt.Sprint(built.Manifest.Folds); now != last {
					changes, last = changes+1, now
				}
				if err = db.PutStates(ctx, built.Accept); err != nil {
					t.Fatal(err)
				}
			}
			for run := range tc.runs {
				ids, err := db.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: fmt.Sprintf("request %d", run), Source: store.Source{Kind: "owner"}}})
				if err != nil {
					t.Fatal(err)
				}
				request = ids[0]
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
				same, err := m.BuildStep(ctx, id, "base", tc.settings)
				if err != nil || fmt.Sprint(same.Manifest.Folds) != last {
					t.Fatalf("unchanged history switched from %s to %v: %v", last, same.Manifest.Folds, err)
				}
				if _, err = db.AppendBatch(ctx, id, []store.Message{{Role: "assistant", Text: "Done."}}); err != nil {
					t.Fatal(err)
				}
				if _, err = m.Prepare(ctx, id, tc.settings, 1, 4); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("%d builds: %d fold-list changes, %d with folds, %d over the soft budget, %d summarizer calls", builds, changes, folded, over, f.calls())
			if folded == 0 || tc.most != nil && changes > tc.most(builds) {
				t.Fatalf("the fold list changed on %d of %d builds, %d with folds", changes, builds, folded)
			}
		})
	}
}

// A 40 KB owner paste fits a 40,000-token window as the current request;
// once later requests and turns push it out of the newest window it folds
// like any exchange, and the original stays.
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
	// Defaults are fitted to the model at creation; this window gets its own.
	settings := store.ResidentSettings{BudgetTokens: 30000, TailTokens: 8000, SegmentTokens: 3000, FoldTokens: 2000, FoldTargetTokens: 1000, MergeFanIn: 6}
	for i := 0; ; i++ {
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		checkStep(t, s.Store, built, settings, lastRequest(t, s.Store, id))
		if err = s.PutStates(ctx, built.Accept); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(built.Manifest.HistoryIDs, ids[0]) {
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

// A fold the request does not strictly need fails nothing: when no stored
// cut fits the budget, the request goes out within 35% over it. Beyond that
// grace, over the input limit or cancelled, the failure stands.
func TestSoftFoldFailureSendsFittingRequest(t *testing.T) {
	ctx := context.Background()
	failure := &SummaryFailure{Class: "provider", Err: errors.New("provider failed")}
	s, id, _ := residentStore(t, 12)
	calls := 0
	failing := func(context.Context, string) (string, error) { calls++; return "", failure }
	m, _ := manager(t, s, failing, testConfig())
	settings := residentSettings()
	settings.BudgetTokens = 13000
	raw, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil || calls != 0 || len(raw.Manifest.Folds) != 0 {
		t.Fatalf("fixture: calls=%d folds=%v err=%v", calls, raw.Manifest.Folds, err)
	}
	level := raw.Manifest.Budget.Level()
	settings.BudgetTokens = level * 100 / 120
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil || calls == 0 || len(built.Manifest.Folds) != 0 || built.Manifest.Budget.Level() <= settings.BudgetTokens {
		t.Fatalf("within grace: calls=%d folds=%v level=%d budget=%d err=%v", calls, built.Manifest.Folds, built.Manifest.Budget.Level(), settings.BudgetTokens, err)
	}
	settings.BudgetTokens = level * 100 / 150
	if _, err = m.BuildStep(ctx, id, "base", settings); !errors.Is(err, failure) {
		t.Fatalf("beyond the grace: %v", err)
	}
	if _, err = residentManager(t, s, failing).BuildStep(ctx, id, "base", residentSettings()); !errors.Is(err, failure) {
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
