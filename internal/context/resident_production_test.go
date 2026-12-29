package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

// frames returns n image blocks as a history row stores them.
func frames(n int) json.RawMessage {
	images := make([]map[string]string, n)
	for i := range images {
		images[i] = map[string]string{"mimeType": "image/png", "data": "iVBORw0KGgo="}
	}
	data, _ := json.Marshal(images)
	return data
}

// frameGroup is one assistant turn that inspects n video frames: a note, a
// call and a result carrying the frames.
func frameGroup(i, n int) []store.Message {
	call := fmt.Sprintf("frames-%d", i)
	return []store.Message{
		{Role: "assistant", Text: fmt.Sprintf("Looking at batch %d. ", i) + strings.Repeat("n", 120)},
		{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: fmt.Sprintf(`{"code":"frames(%d)"}`, i)},
		{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: "exit 0 " + strings.Repeat("r", 200), Images: frames(n)},
	}
}

// frameCounts are the 13 frame results of the regression shape: 115 frames.
var frameCounts = []int{10, 10, 9, 8, 10, 7, 9, 8, 10, 9, 5, 10, 10}

func numbered(rows []store.Message) []store.Message {
	for i := range rows {
		rows[i].ID = int64(i + 1)
	}
	return rows
}

// Text and call arguments count in UTF-16 code units, a token per four
// rounded up, and a call adds 20; media, provider data and host notes count
// nothing.
func TestSegmentWeightCountsTextAndCalls(t *testing.T) {
	for _, c := range []struct {
		msg  store.Message
		want int
	}{
		{store.Message{Role: "user", Text: "abcd"}, 1},
		{store.Message{Role: "user", Text: "abcde"}, 2},
		{store.Message{Role: "user", Text: "\U0001F680\U0001F680"}, 1},
		{store.Message{Role: "user", Text: "r\u00e9sum\u00e9 \u5831\u544a"}, 3},
		{store.Message{Role: "assistant", ToolCallID: "c", Arguments: `{"code":"x"}`}, 3 + 20},
		{store.Message{Role: "tool", ToolCallID: "c", Text: "exit 0", Images: frames(10), ProviderData: json.RawMessage(`{"x":"` + strings.Repeat("p", 4000) + `"}`)}, 2},
		{store.Message{Role: "user", Text: "ok", Source: store.Source{Kind: "owner", Via: "voice"}}, 1},
	} {
		if got := segmentWeight(c.msg); got != c.want {
			t.Errorf("%q: weight %d, want %d", c.msg.Text+c.msg.Arguments, got, c.want)
		}
	}
}

// The 13 frame results (115 frames) of the regression shape weigh over
// 40 000 tokens each under the media allowance, which closed one segment per
// result. Text-only, they share segments.
func TestSegmentEndIgnoresFrames(t *testing.T) {
	var rows []store.Message
	for i, n := range frameCounts {
		rows = append(rows, frameGroup(i, n)...)
	}
	rows = numbered(rows)
	cfg, _ := normalizeConfig(testConfig())
	total := 0
	for i, n := range frameCounts {
		total += n
		if old, err := residentTokens(rows[3*i:3*i+3], cfg); err != nil || n == 10 && old <= 40960 {
			t.Fatalf("group %d: media weight %d (%v)", i, old, err)
		}
	}
	if total != 115 {
		t.Fatalf("%d frames", total)
	}
	if end, full, err := segmentEnd(rows, 3000); err != nil || full || end != len(rows) {
		t.Fatalf("target 3000: end %d of %d, full %v (%v)", end, len(rows), full, err)
	}
	weight := 0
	for _, msg := range rows[:3] {
		weight += segmentWeight(msg)
	}
	end, full, err := segmentEnd(rows, 4*weight)
	if err != nil || !full || end != 12 {
		t.Fatalf("target of four groups: end %d, full %v (%v)", end, full, err)
	}
}

// A segment closes after the group that brings it to the target with at
// least four messages, never inside a group and never before an unfinished
// exchange; a tiny correction counts as a message and stays in order.
func TestSegmentEndThresholds(t *testing.T) {
	owner := store.Source{Kind: "owner"}
	big := strings.Repeat("x", 4*9000)
	for _, c := range []struct {
		name   string
		rows   []store.Message
		target int
		end    int
		full   bool
	}{
		{"one large exchange waits for four messages", []store.Message{
			{Role: "user", Text: big, Source: owner}, {Role: "assistant", Text: "ok"},
		}, 3000, 2, false},
		{"a tiny correction is the fourth message", []store.Message{
			{Role: "user", Text: big, Source: owner}, {Role: "assistant", Text: "ok"},
			{Role: "user", Text: "no, v2", Source: owner}, {Role: "assistant", Text: "ok, v2"},
			{Role: "user", Text: "next", Source: owner},
		}, 3000, 4, true},
		{"exactly the target closes", []store.Message{
			{Role: "user", Text: strings.Repeat("a", 400), Source: owner}, {Role: "assistant", Text: strings.Repeat("b", 400)},
			{Role: "user", Text: strings.Repeat("c", 400), Source: owner}, {Role: "assistant", Text: strings.Repeat("d", 400)},
			{Role: "user", Text: "e", Source: owner},
		}, 400, 4, true},
		{"one below the target stays open", []store.Message{
			{Role: "user", Text: strings.Repeat("a", 400), Source: owner}, {Role: "assistant", Text: strings.Repeat("b", 400)},
			{Role: "user", Text: strings.Repeat("c", 400), Source: owner}, {Role: "assistant", Text: strings.Repeat("d", 396)},
		}, 400, 4, false},
		{"a call group closes whole", []store.Message{
			{Role: "user", Text: big, Source: owner}, {Role: "assistant", Text: "running"},
			{Role: "assistant", ToolCallID: "c1", Arguments: "{}"}, {Role: "tool", ToolCallID: "c1", Text: "exit 0"},
			{Role: "assistant", Text: "done"},
		}, 3000, 4, true},
		{"an unfinished exchange ends the candidate", []store.Message{
			{Role: "user", Text: "go", Source: owner}, {Role: "assistant", Text: "running"},
			{Role: "assistant", ToolCallID: "c1", Arguments: "{}"},
			{Role: "user", Text: big, Source: owner},
		}, 3000, 1, false},
	} {
		end, full, err := segmentEnd(numbered(c.rows), c.target)
		if err != nil || end != c.end || full != c.full {
			t.Errorf("%s: end %d full %v (%v), want %d %v", c.name, end, full, err, c.end, c.full)
		}
	}
}

func roots(levels ...int) []store.SummaryRecord {
	out := make([]store.SummaryRecord, len(levels))
	for i, level := range levels {
		out[i] = store.SummaryRecord{ID: int64(i + 1), Level: level, FromID: int64(10 * i), ThroughID: int64(10*i + 9)}
	}
	return out
}

func repeat(level, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = level
	}
	return out
}

// Runs that can still grow merge k at a time and never leave one record
// behind a merge; stranded runs merge whole from two, in balanced groups.
func TestMergesRunsLikeFanIn(t *testing.T) {
	for _, c := range []struct {
		levels []int
		k      int
		want   []action
	}{
		{repeat(1, 5), 6, nil},
		{repeat(1, 6), 6, []action{{level: 2, first: 0, count: 6}}},
		{repeat(1, 7), 6, []action{{level: 2, first: 0, count: 5}}},
		{repeat(1, 13), 6, []action{{level: 2, first: 0, count: 6}, {level: 2, first: 6, count: 5}}},
		{repeat(1, 3), 2, []action{{level: 2, first: 0, count: 2}}},
		{append(repeat(2, 5), 1, 1, 1), 6, nil},
		{[]int{1, 3, 1}, 6, nil},
		{[]int{1, 1, 2, 1, 1}, 6, []action{{level: 2, first: 0, count: 2}}},
		{append(repeat(1, 3), 2, 1), 6, []action{{level: 2, first: 0, count: 3}}},
		{append(repeat(1, 7), 2), 6, []action{{level: 2, first: 0, count: 4}, {level: 2, first: 4, count: 3}}},
		{append(repeat(1, 13), 3), 6, []action{{level: 2, first: 0, count: 5}, {level: 2, first: 5, count: 4}, {level: 2, first: 9, count: 4}}},
		{append(repeat(1, 3), 2), 2, []action{{level: 2, first: 0, count: 2}}},
	} {
		if got := merges(roots(c.levels...), c.k); !reflect.DeepEqual(got, c.want) {
			t.Errorf("levels %v k %d: %+v, want %+v", c.levels, c.k, got, c.want)
		}
	}
}

// segmentRows is an owner request and n exchanges of 4 messages that each
// close one segment at target 600, then the current request.
func segmentRows(n int) []store.Message {
	owner := store.Source{Kind: "owner"}
	rows := []store.Message{{Role: "user", Text: "start", Source: owner}}
	for i := range n {
		rows = append(rows,
			store.Message{Role: "user", Text: fmt.Sprintf("ask %d ", i) + strings.Repeat("q", 600)},
			store.Message{Role: "assistant", Text: strings.Repeat("a", 600)},
			store.Message{Role: "user", Text: "ok"},
			store.Message{Role: "assistant", Text: strings.Repeat("b", 1200)})
	}
	return numbered(append(rows, store.Message{Role: "user", Text: "current", Source: owner}))
}

// Background production holds the newest closed segment back until another
// closes after it and stops at maxSpeculativeL1 unmerged L1s; the foreground
// takes the newest closed segment, then merges at two and finally the
// unclosed segment, only when nothing else is planned.
func TestProductionPlanHoldbackAndForeground(t *testing.T) {
	settings := store.ResidentSettings{BudgetTokens: 100000, TailTokens: 10, SegmentTokens: 600, FoldTokens: 300, MergeFanIn: 6}
	plan := func(l layout, background bool) []action {
		t.Helper()
		acts, err := productionPlan(l, settings, background, !background)
		if err != nil {
			t.Fatal(err)
		}
		return acts
	}
	// The layouts hold only foldable history: without the current request.
	rows := segmentRows(2)
	rows = rows[:len(rows)-1]
	if got := plan(layout{active: rows[1:5]}, true); got != nil {
		t.Fatalf("one closed segment, background: %+v", got)
	}
	if got := plan(layout{active: rows[1:5]}, false); !reflect.DeepEqual(got, []action{{level: 1, end: 4}}) {
		t.Fatalf("one closed segment, foreground: %+v", got)
	}
	if got := plan(layout{active: rows[1:]}, true); !reflect.DeepEqual(got, []action{{level: 1, end: 4}}) {
		t.Fatalf("two closed segments, background: %+v", got)
	}
	partial := rows[1:4]
	if acts, err := productionPlan(layout{active: partial}, settings, false, false); err != nil || len(acts) != 0 {
		t.Fatalf("partial consumed before hard pressure: %v %v", acts, err)
	}
	if got := plan(layout{active: partial}, true); got != nil {
		t.Fatalf("unclosed segment, background: %+v", got)
	}
	if got := plan(layout{folds: roots(1, 1), active: partial}, false); !reflect.DeepEqual(got, []action{{level: 2, first: 0, count: 2}, {level: 1, end: 3}}) {
		t.Fatalf("unclosed segment, foreground: %+v", got)
	}
	if got := plan(layout{folds: roots(1, 1), active: rows[1:]}, false); !reflect.DeepEqual(got, []action{{level: 1, end: 4}}) {
		t.Fatalf("closed segment and two folds, foreground: %+v", got)
	}
	capped := layout{folds: roots(append(repeat(2, 5), repeat(1, maxSpeculativeL1)...)...), active: rows[1:]}
	if got := plan(capped, true); len(got) == 0 || got[0].level != 2 || slicesContainL1(got) {
		t.Fatalf("at the speculative cap, background: %+v", got)
	}
	if got := plan(capped, false); len(got) == 0 || got[0] != (action{level: 1, end: 4}) {
		t.Fatalf("at the speculative cap, foreground: %+v", got)
	}
}

func slicesContainL1(acts []action) bool {
	for _, a := range acts {
		if a.level == 1 {
			return true
		}
	}
	return false
}

// frameStore is a Resident whose history is an owner request, the 13 frame
// results, plain exchanges and the current request.
func frameStore(t *testing.T, exchanges int) (*meteredStore, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := store.Source{Kind: "owner"}
	rows := []store.Message{{Role: "user", Text: "Watch the recording.", Source: owner}}
	for i, n := range frameCounts {
		rows = append(rows, frameGroup(i, n)...)
	}
	for i := range exchanges {
		rows = append(rows,
			store.Message{Role: "user", Text: fmt.Sprintf("ask %d ", i) + strings.Repeat("q", 600), Source: owner},
			store.Message{Role: "assistant", Text: strings.Repeat("a", 1200)})
	}
	rows = append(rows, store.Message{Role: "user", Text: "current", Source: owner})
	if _, err = db.AppendBatch(ctx, id, rows); err != nil {
		t.Fatal(err)
	}
	return &meteredStore{Store: db}, id
}

var frameSettings = store.ResidentSettings{BudgetTokens: 100000, TailTokens: 700, SegmentTokens: 600, FoldTokens: 300, MergeFanIn: 6}

// l1Ends returns the end of every stored L1 record, oldest first.
func l1Ends(t *testing.T, s *meteredStore, id string) []int64 {
	t.Helper()
	var ends []int64
	for _, r := range records(t, s.Store, id) {
		if r.Level == 1 {
			ends = append(ends, r.ThroughID)
		}
	}
	return ends
}

// Preparation writes L1s for contiguous closed segments from the oldest,
// holding the newest closed one back; the frame results share segments; six
// L1s merge into an L2; the layout is not touched.
func TestPrepareProducesClosedSegments(t *testing.T) {
	ctx := context.Background()
	s, id := frameStore(t, 12)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	if _, err := m.Prepare(ctx, id, frameSettings, 1, 1000); err != nil {
		t.Fatal(err)
	}
	rows, err := s.TimedMessagesFrom(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	stored := records(t, s.Store, id)
	if len(stored) == 0 {
		t.Fatal("nothing prepared")
	}
	index, err := m.sourceIndex(ctx, id, residentConfig())
	if err != nil {
		t.Fatal(err)
	}
	// The frames in the opening do not shorten it: it counts text.
	at, _, _ := index.windows(frameSettings, Manifest{})
	if at < 2 || stored[0].FromID != rows[0].ID || stored[0].ThroughID != rows[at-1].ID {
		t.Fatalf("expected a separate opening record of %d rows: %+v", at, stored[0])
	}
	limit, err := foldable(rows, frameSettings.TailTokens, residentConfig())
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{rows[at-1].ID}
	for {
		end, full, err := segmentEnd(rows[at:limit], frameSettings.SegmentTokens)
		if err != nil {
			t.Fatal(err)
		}
		if !full {
			break
		}
		want = append(want, rows[at+end-1].ID)
		at += end
	}
	if got := l1Ends(t, s, id); len(want) < 7 || !reflect.DeepEqual(got, want[:len(want)-1]) {
		t.Fatalf("L1 ends %v, closed segments end %v", got, want)
	}
	frameEnd := rows[3*len(frameCounts)].ID
	l1, l2 := 0, 0
	for _, r := range stored {
		switch {
		case r.Level == 1 && r.FromID > rows[0].ID && r.FromID <= frameEnd:
			l1++
		case r.Level == 2:
			l2++
		}
	}
	if l1 > 3 || l2 == 0 {
		t.Fatalf("%d L1s over 13 frame results, %d L2s: %+v", l1, l2, stored)
	}
	if data, err := s.GetState(ctx, "context:projection:"+id); err != nil || len(data) != 0 {
		t.Fatalf("Prepare wrote the projection: %s %v", data, err)
	}
}

// A cancelled preparation keeps what it stored, and the next pass resumes at
// the same boundaries as an uninterrupted one.
func TestPrepareResumesAfterCancel(t *testing.T) {
	ctx := context.Background()
	s, id := frameStore(t, 12)
	if _, err := residentManager(t, s, (&fakeFolds{}).summarize).Prepare(ctx, id, frameSettings, 1, 1000); err != nil {
		t.Fatal(err)
	}
	want := l1Ends(t, s, id)

	s, id = frameStore(t, 12)
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := 0
	m := residentManager(t, s, func(context.Context, string) (string, error) {
		if calls++; calls == 3 {
			cancel()
		}
		return "I folded this.", nil
	})
	if n, err := m.Prepare(cancelled, id, frameSettings, 1, 1000); !errors.Is(err, context.Canceled) || n != 3 {
		t.Fatalf("calls=%d err=%v", n, err)
	}
	if got := l1Ends(t, s, id); !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("after cancel %v, want %v", got, want[:2])
	}
	if _, err := m.Prepare(ctx, id, frameSettings, 1, 1000); err != nil {
		t.Fatal(err)
	}
	if got := l1Ends(t, s, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("resumed %v, want %v", got, want)
	}
}

func TestEarlierImagesGiveWayWithoutFolding(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := []store.Message{{Role: "user", Text: strings.Repeat("q", 13000), Source: store.Source{Kind: "owner"}}}
	for i := range 3 {
		size := 4 << 20
		if i == 0 {
			size++ // One byte over the shared request budget across three results.
		}
		page := imagesJSON('a', size)
		call := fmt.Sprintf("v%d", i)
		rows = append(rows, store.Message{Role: "assistant", Text: "Checking."}, store.Message{Role: "assistant", ToolName: "python_repl", ToolCallID: call, Arguments: `{"code":"check()"}`}, store.Message{Role: "tool", ToolCallID: call, Images: page, Text: "Frames."})
	}
	ids, err := db.AppendBatch(ctx, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "memory"}}, db, (&fakeFolds{}).summarize, Config{ContextTokens: 400000, ImageTokens: 40960})
	if err != nil {
		t.Fatal(err)
	}
	settings := store.DefaultResidentSettings()
	a, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Manifest.Folds) != 0 || !reflect.DeepEqual(a.Manifest.HistoryIDs, ids) || a.Manifest.Budget.ImageBytes != 4<<20 {
		t.Fatalf("unexpected layout: %+v", a.Manifest)
	}
	if len(a.History[3].Images) != 0 || !strings.Contains(a.History[3].Text, fmt.Sprintf("stead.recall.image(%d, index)", ids[3])) || len(a.History[9].Images) == 0 {
		t.Fatal("the older pages must give way to labels, the newest must stay")
	}
}

func TestRequestSeamWaitsForHardPressure(t *testing.T) {
	settings := store.DefaultResidentSettings()
	for _, before := range []bool{false, true} {
		rows := []store.Message{{Role: "user", Text: strings.Repeat("q", 13000)}, {Role: "assistant", Text: "Checking."}, {Role: "assistant", ToolCallID: "call", Arguments: "{}"}, {Role: "tool", ToolCallID: "call", Text: "output"}}
		request := int64(1)
		if before {
			rows = append([]store.Message{{Role: "assistant", Text: "ready"}}, rows...)
			request++
		}
		l := layout{active: numbered(rows), request: request}
		for _, background := range []bool{false, true} {
			if acts, err := productionPlan(l, settings, background, false); err != nil || len(acts) != 0 {
				t.Fatalf("premature seam: %v %v", acts, err)
			}
		}
		if acts, err := productionPlan(l, settings, false, true); err != nil || len(acts) != 1 || acts[0].end != 1 {
			t.Fatalf("missing emergency seam: %v %v", acts, err)
		}
	}
}
