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
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func (f *fakeState) FoldAt(ctx context.Context, conversation string, level int, from int64) (store.SummaryRecord, error) {
	for _, r := range f.summaries {
		if r.ConversationID == conversation && r.FromID == from && r.Level == level {
			return r, ctx.Err()
		}
	}
	return store.SummaryRecord{}, store.ErrNotFound
}
func (f *fakeState) AddFold(context.Context, store.SummaryRecord, int64) (store.SummaryRecord, error) {
	return store.SummaryRecord{}, errors.New("fakeState has no Resident")
}
func (f *fakeState) Resident(context.Context, string) (store.ResidentState, error) {
	return store.ResidentState{}, store.ErrNotFound
}

func (f *fakeState) TimedMessagesFrom(ctx context.Context, id string, first int64) ([]store.Message, error) {
	return f.MessagesFrom(ctx, id, first)
}
func (f *fakeState) NextMessageIDs(ctx context.Context, _ string, after []int64) ([]int64, error) {
	next := make([]int64, len(after))
	for i, id := range after {
		for _, m := range f.messages {
			if m.ID > id {
				next[i] = m.ID
				break
			}
		}
	}
	return next, ctx.Err()
}
func (f *fakeState) MessageTimes(ctx context.Context, _ string, _ []int64) (map[int64]int64, error) {
	return nil, ctx.Err()
}

// meteredStore counts whole-history reads and where bounded reads start.
type meteredStore struct {
	*store.Store
	full  int
	froms []int64
}

func (s *meteredStore) Messages(ctx context.Context, id string) ([]store.Message, error) {
	s.full++
	return s.Store.Messages(ctx, id)
}
func (s *meteredStore) TimedMessagesFrom(ctx context.Context, id string, first int64) ([]store.Message, error) {
	s.froms = append(s.froms, first)
	return s.Store.TimedMessagesFrom(ctx, id, first)
}

// residentSettings keep about two exchanges of residentStore in the tail and
// fold about three at a time.
func residentSettings() store.ResidentSettings {
	return store.ResidentSettings{BudgetTokens: 6000, TailTokens: 700, SegmentTokens: 1400, FoldTokens: 500}
}

// residentStore holds a Resident whose rows interleave with another
// conversation's, so its message IDs are not consecutive. Exchange 3 has a
// tool packet; the last row is the current owner request. It returns the
// Resident's message IDs in order.
func residentStore(t *testing.T, exchanges int) (*meteredStore, string, []int64) {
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
	other, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	add := func(messages ...store.Message) {
		added, err := db.AppendBatch(ctx, id, messages)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, added...)
		if _, err = db.AppendBatch(ctx, other, []store.Message{{Role: "user", Text: "neighbour-secret"}}); err != nil {
			t.Fatal(err)
		}
	}
	owner := store.Source{Kind: "owner"}
	for i := 0; i < exchanges; i++ {
		add(store.Message{Role: "user", Text: "request " + strings.Repeat("q", 1200), Source: owner})
		if i == 3 {
			add(store.Message{Role: "assistant", Text: "Running."},
				store.Message{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"run()"}`})
			add(store.Message{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: "exit 0"})
		}
		add(store.Message{Role: "assistant", Text: "answer " + strings.Repeat("a", 1200)})
	}
	add(store.Message{Role: "user", Text: "current request", Source: owner})
	return &meteredStore{Store: db}, id, ids
}

// residentConfig has an input limit of 7700 tokens, so residentStore(t, 12)
// does not fit without folds.
func residentConfig() Config {
	cfg := testConfig()
	cfg.ContextTokens = 8000
	return cfg
}

func residentManager(t *testing.T, state State, summarize SummarizeFunc) *Manager {
	t.Helper()
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, state, summarize, residentConfig())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func acceptedManifest(t *testing.T, built Assembly, id string) Manifest {
	t.Helper()
	var p projection
	if err := json.Unmarshal(built.Accept["context:projection:"+id], &p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Manifest, built.Manifest) {
		t.Fatal("Accept differs from the assembly's manifest")
	}
	return p.Manifest
}

// checkLayout requires folds and verbatim history to cover the Resident's
// rows exactly once, in order, without gaps.
func checkLayout(t *testing.T, s *meteredStore, manifest Manifest, ids []int64) {
	t.Helper()
	raw := manifest.HistoryIDs
	next := 0
	for _, foldID := range manifest.Folds {
		f, err := s.Summary(context.Background(), foldID)
		if err != nil {
			t.Fatal(err)
		}
		for len(raw) > 0 && raw[0] < f.FromID {
			if next >= len(ids) || ids[next] != raw[0] {
				t.Fatalf("unexpected raw [m%d] at %d", raw[0], next)
			}
			next++
			raw = raw[1:]
		}
		if f.Level < 1 || next >= len(ids) || f.FromID != ids[next] {
			t.Fatalf("unexpected fold %d at %d", foldID, next)
		}
		for next < len(ids) && ids[next] < f.ThroughID {
			next++
		}
		if next >= len(ids) || ids[next] != f.ThroughID {
			t.Fatalf("missing end of fold %d", foldID)
		}
		next++
	}
	if !reflect.DeepEqual(raw, ids[next:]) {
		t.Fatalf("verbatim %v, want %v", raw, ids[next:])
	}
}

func TestBuildStepFoldsOnlyIntoPreparedRecordsAndReusesThem(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 12)
	calls := 0
	m := residentManager(t, s, func(_ context.Context, prompt string) (string, error) {
		calls++
		if strings.Contains(prompt, "neighbour-secret") || !strings.Contains(prompt, "first person") {
			t.Fatal("fold prompt leaks another conversation or is not the fold prompt")
		}
		return "I answered the owner's requests.", nil
	})
	built, err := m.BuildStep(ctx, id, "base", residentSettings())
	if err != nil {
		t.Fatal(err)
	}
	manifest := acceptedManifest(t, built, id)
	if calls == 0 || len(manifest.Folds) > calls || manifest.MemorySHA != "rev-A" {
		t.Fatalf("calls=%d manifest=%+v", calls, manifest)
	}
	checkLayout(t, s, manifest, ids)
	last := built.History[len(built.History)-1]
	if !strings.HasPrefix(last.Text, "current request\n[host time] ") || !strings.Contains(last.Text, "after the owner's previous message here") || !strings.Contains(last.Text, "after your previous turn") {
		t.Fatalf("current request not verbatim with its time: %q", last.Text)
	}
	if source, err := s.ConversationMessage(ctx, id, last.ID); err != nil || source.Text != "current request" {
		t.Fatalf("event time reached the source row: %q %v", source.Text, err)
	}
	window, err := s.TimedMessagesFrom(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var owner, turn int64
	for _, msg := range window {
		if msg.ID > manifest.SummaryThrough {
			break
		}
		if msg.Role == "user" {
			owner = msg.CreatedNS
		} else if msg.Role == "assistant" {
			turn = msg.CreatedNS
		}
	}
	if owner == 0 || manifest.OwnerNS != owner || manifest.TurnNS != turn {
		t.Fatalf("carried times %d/%d, want %d/%d", manifest.OwnerNS, manifest.TurnNS, owner, turn)
	}
	for _, f := range manifest.Folds {
		record, _ := s.Summary(ctx, f)
		if record.ThroughID == ids[7] || record.ThroughID == ids[8] {
			t.Fatal("a fold splits the tool packet")
		}
	}
	if !strings.Contains(built.System, "# Folded history") || !strings.Contains(fmt.Sprint(built.History), "I answered the owner's requests.") || strings.Contains(built.System, "I answered the owner's requests.") {
		t.Fatal("fold pairs not interleaved with history")
	}
	if data, err := s.GetState(ctx, "context:projection:"+id); err != nil || len(data) != 0 {
		t.Fatalf("BuildStep wrote the projection: %s %v", data, err)
	}

	// The step was discarded: the next build reuses the prepared folds.
	made := calls
	again, err := m.BuildStep(ctx, id, "base", residentSettings())
	if err != nil || calls != made || !reflect.DeepEqual(again.Manifest.Folds, manifest.Folds) {
		t.Fatalf("calls=%d folds=%v err=%v", calls, again.Manifest.Folds, err)
	}
	if again.System != built.System || !reflect.DeepEqual(again.History, built.History) {
		t.Fatal("a rebuild renders a different request")
	}

	// Accepted: the next build reads only from the boundary and folds nothing.
	if err = s.PutStates(ctx, again.Accept); err != nil {
		t.Fatal(err)
	}
	s.full, s.froms = 0, nil
	third, err := m.BuildStep(ctx, id, "base", residentSettings())
	if err != nil {
		t.Fatal(err)
	}
	if s.full != 0 || len(s.froms) != 0 || calls != made {
		t.Fatalf("full=%d froms=%v calls=%d", s.full, s.froms, calls)
	}
	checkLayout(t, s, acceptedManifest(t, third, id), ids)
}

func TestBuildStepFailureKeepsAcceptedProjection(t *testing.T) {
	ctx := context.Background()
	failure := errors.New("provider failed")
	for _, kind := range []string{"error", "cancel", "oversized", "later"} {
		t.Run(kind, func(t *testing.T) {
			s, id, ids := residentStore(t, 12)
			stepCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			calls := 0
			m := residentManager(t, s, func(_ context.Context, _ string) (string, error) {
				calls++
				switch {
				case kind == "error", kind == "later" && calls > 1:
					return "", failure
				case kind == "cancel":
					cancel()
				case kind == "oversized":
					return strings.Repeat("x", 501), nil
				}
				return "I folded this.", nil
			})
			if _, err := m.BuildStep(stepCtx, id, "base", residentSettings()); err == nil {
				t.Fatal("failed fold accepted")
			}
			if data, _ := s.GetState(ctx, "context:projection:"+id); len(data) != 0 {
				t.Fatal("failure wrote the projection")
			}
			_, err := s.FoldAt(ctx, id, 1, ids[0])
			if kind == "later" {
				if err != nil {
					t.Fatalf("completed fold not kept: %v", err)
				}
				fresh := residentManager(t, s, func(context.Context, string) (string, error) { calls++; return "I folded more.", nil })
				built, err := fresh.BuildStep(ctx, id, "base", residentSettings())
				if err != nil {
					t.Fatal(err)
				}
				checkLayout(t, s, built.Manifest, ids)
				return
			}
			if !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("failed fold persisted: %v", err)
			}
		})
	}
}

func TestBuildOverflowStepProtectsTailAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	owner := store.Source{Kind: "owner"}
	ids, err := s.AppendBatch(ctx, id, []store.Message{
		{Role: "user", Text: "old " + strings.Repeat("q", 1200), Source: owner},
		{Role: "assistant", Text: "old " + strings.Repeat("a", 1200)},
		{Role: "user", Text: "small request", Source: owner},
		{Role: "assistant", Text: "small answer"},
		{Role: "user", Text: "newest request", Source: owner},
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	m := residentManager(t, s, func(context.Context, string) (string, error) { calls++; return "I folded this.", nil })
	built, err := m.BuildStep(ctx, id, "base", residentSettings())
	if err != nil || calls != 0 || len(built.Manifest.Folds) != 0 {
		t.Fatalf("under budget folded: calls=%d err=%v", calls, err)
	}
	settings := residentSettings()
	settings.TailTokens = 300
	built, err = m.BuildOverflowStep(ctx, id, "base", settings, built.Manifest.Resolution.Tokens)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's "current request" is the first row; the tail keeps the small exchange.
	if calls != 2 || !reflect.DeepEqual(built.Manifest.HistoryIDs[1:], ids[2:]) {
		t.Fatalf("calls=%d history=%v", calls, built.Manifest.HistoryIDs)
	}
	if err = s.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	if _, err = m.BuildOverflowStep(ctx, id, "base", settings, built.Manifest.Resolution.Tokens); !errors.Is(err, ErrBudget) {
		t.Fatalf("overflow with nothing to fold: %v", err)
	}
	if data, _ := s.GetState(ctx, "context:projection:"+id); !reflect.DeepEqual(json.RawMessage(data), built.Accept["context:projection:"+id]) {
		t.Fatal("failed overflow changed the accepted projection")
	}
}

// A fold prepared under other settings or an earlier step that reaches into
// what is now the protected tail is not used, so it cannot hide that tail.
func TestPreparedFoldIntoProtectedTailIsNotUsed(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 4)
	if _, err := s.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: ids[0], ThroughID: ids[len(ids)-1], Text: "I did everything.", CreatedNS: 1, Level: 1}, 1); err != nil {
		t.Fatal(err)
	}
	m := residentManager(t, s, func(context.Context, string) (string, error) { t.Fatal("start already prepared"); return "", nil })
	settings := store.ResidentSettings{BudgetTokens: 3000, TailTokens: 1000, SegmentTokens: 2000, FoldTokens: 500}
	built, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if built.Manifest.Budget.Level() < settings.BudgetTokens {
		t.Fatal("fixture below the fold threshold")
	}
	if len(built.Manifest.Folds) != 0 || !reflect.DeepEqual(built.Manifest.HistoryIDs, ids) {
		t.Fatalf("expired fold used: %+v", built.Manifest)
	}
}

func TestEventTimesComeFromSourceAndCarryAcrossFolds(t *testing.T) {
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC).UnixNano()
	at := func(minutes int) int64 { return base + int64(minutes)*int64(time.Minute) }
	owner := store.Source{Kind: "owner"}
	rows := []store.Message{
		{ID: 1, Role: "user", Text: "first", Source: owner, CreatedNS: at(0)},
		{ID: 3, Role: "assistant", Text: "done", CreatedNS: at(2)},
		{ID: 4, Role: "user", Text: "job fired", Source: store.Source{Kind: "job", Event: "job"}, CreatedNS: at(40)},
		{ID: 7, Role: "assistant", Text: "noted", CreatedNS: at(41)},
		{ID: 9, Role: "user", Text: "next", Source: owner, CreatedNS: at(185)},
	}
	whole := withEventTimes(rows, carry{})
	if whole[0].Text != "first\n[host time] "+clock(at(0))+"; [m1]" {
		t.Fatalf("first event: %q", whole[0].Text)
	}
	if want := "next\n[host time] " + clock(at(185)) + "; 3h 5m after the owner's previous message here; 2h 24m after your previous turn; [m9]"; whole[4].Text != want {
		t.Fatalf("got %q\nwant %q", whole[4].Text, want)
	}
	var c carry
	for _, msg := range rows[:3] {
		c.see(msg)
	}
	if after := withEventTimes(rows[3:], c); !reflect.DeepEqual(after, whole[3:]) {
		t.Fatal("folding changed the event times after the boundary")
	}
	if rows[4].Text != "next" || whole[1].Text != "done" {
		t.Fatal("source rows or assistant rows changed")
	}
}

func TestBuildStepRejectsBrokenLayoutAndSettings(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 4)
	m := residentManager(t, s, nil)
	if _, err := m.BuildStep(ctx, id, "base", store.ResidentSettings{}); err == nil {
		t.Fatal("invalid settings accepted")
	}
	add := func(level int, from, through int64) int64 {
		r := store.SummaryRecord{ConversationID: id, FromID: from, ThroughID: through, Text: "x", CreatedNS: 1, Level: level}
		var err error
		if level == 0 {
			r.ID, err = s.AddSummary(ctx, r, nil)
		} else {
			r, err = s.AddFold(ctx, r, 1)
		}
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	a, b, c, cumulative := add(1, ids[0], ids[1]), add(1, ids[2], ids[3]), add(1, ids[5], ids[6]), add(0, ids[0], ids[1])
	for name, manifest := range map[string]Manifest{
		"gap":        {Folds: []int64{a, c}, SummaryThrough: ids[6]},
		"start":      {Folds: []int64{b}, SummaryThrough: ids[3]},
		"order":      {Folds: []int64{b, a}, SummaryThrough: ids[1]},
		"boundary":   {Folds: []int64{a, b}, SummaryThrough: ids[1]},
		"cumulative": {Folds: []int64{cumulative}, SummaryThrough: ids[1]},
		"missing":    {Folds: []int64{a + 100}, SummaryThrough: ids[1]},
	} {
		data, _ := json.Marshal(projection{Manifest: manifest})
		if err := s.PutState(ctx, "context:projection:"+id, data); err != nil {
			t.Fatal(err)
		}
		if _, err := m.BuildStep(ctx, id, "base", residentSettings()); err == nil {
			t.Errorf("%s: broken layout accepted", name)
		}
	}
}

// A long run after one owner request: closed packets and host wakes after the
// request fold, the request stays verbatim beside the folds exactly once with
// its sender, the configured tail and the open packet stay, and a restart and
// a later request carry the right request.
func TestBuildStepFoldsLongRunAfterOneRequest(t *testing.T) {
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
	other, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	add := func(messages ...store.Message) []int64 {
		added, err := db.AppendBatch(ctx, id, messages)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.AppendBatch(ctx, other, []store.Message{{Role: "user", Text: "neighbour-secret", Source: store.Source{Kind: "owner"}}}); err != nil {
			t.Fatal(err)
		}
		return added
	}
	packets := 0
	run := func(n int) {
		for range n {
			packets++
			call := fmt.Sprintf("c%d", packets)
			if packets%4 == 0 {
				add(store.Message{Role: "user", Text: "job fired", Source: store.Source{Kind: "job", Event: "job"}})
			}
			add(store.Message{Role: "assistant", Text: fmt.Sprintf("Step %d. ", packets) + strings.Repeat("n", 300)},
				store.Message{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"step()"}`})
			add(store.Message{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: "exit 0 " + strings.Repeat("r", 600)})
		}
	}
	body := "Ship the r\u00e9sum\u00e9 report \u2014 \u5831\u544a\u66f8\u3092\u9001\u3063\u3066 \U0001F680 today"
	first := add(store.Message{Role: "user", Text: "[Slack: #ops from the owner]\n" + body, Source: store.Source{Kind: "owner", Via: "slack", Relation: "owner"}})[0]
	run(30)
	// The open packet: its result is not in yet.
	add(store.Message{Role: "assistant", Text: "Running the last step."},
		store.Message{Role: "assistant", ToolCallID: "open", ToolName: "python_repl", Arguments: `{"code":"last()"}`})

	settings := residentSettings()
	folds := 0
	summarize := func(ctx context.Context, prompt string) (string, error) {
		if FoldOutputLimit(ctx) != settings.FoldTokens || !strings.Contains(prompt, "Stay under 500 bytes of UTF-8 text") {
			t.Fatalf("fold call allowance %d", FoldOutputLimit(ctx))
		}
		folds++
		return fmt.Sprintf("I worked, part %d.", folds), nil
	}
	m := residentManager(t, db, summarize)
	cfg := residentConfig()
	step := func(want int64) Assembly {
		t.Helper()
		if _, err := m.Prepare(ctx, id, settings, 1, 100); err != nil {
			t.Fatal(err)
		}
		built, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatal(err)
		}
		var p projection
		if err := json.Unmarshal(built.Accept["context:projection:"+id], &p); err != nil {
			t.Fatal(err)
		}
		if p.Request != 0 {
			t.Fatal("raw request also copied to system")
		}
		rows, err := db.TimedMessagesFrom(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, msg := range rows {
			ids = append(ids, msg.ID)
		}
		checkLayout(t, &meteredStore{Store: db}, built.Manifest, ids)
		end, err := foldable(rows, settings.TailTokens, cfg)
		if err != nil || rows[end].ID < built.Manifest.HistoryIDs[0] {
			t.Fatalf("verbatim starts at [m%d], after the configured tail at [m%d] (%v)", built.Manifest.HistoryIDs[0], rows[end].ID, err)
		}
		parts, _ := groups(rows)
		ends := map[int64]bool{}
		for _, g := range parts {
			ends[rows[g.end-1].ID] = g.complete
		}
		for _, foldID := range built.Manifest.Folds {
			if f, _ := db.Summary(ctx, foldID); !ends[f.ThroughID] {
				t.Fatalf("fold %d ends inside a packet at [m%d]", foldID, f.ThroughID)
			}
		}
		if strings.Contains(built.System, "neighbour-secret") {
			t.Fatal("another conversation leaked")
		}
		if want != 0 {
			count := 0
			for _, msg := range built.History {
				if msg.ID == want {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("request [m%d] present %d times", want, count)
			}
		}
		return built
	}

	built := step(first)
	if folds == 0 || !strings.Contains(built.History[0].Text, body) || built.History[0].Source.Relation != "owner" || strings.Contains(built.System, body) {
		t.Fatal("original owner request missing or duplicated")
	}
	if err = db.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}

	// Restart, more host-woken packets: they fold too, the request stays.
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = store.Open(path); err != nil {
		t.Fatal(err)
	}
	m = residentManager(t, db, summarize)
	add(store.Message{Role: "tool", ToolCallID: "open", ToolName: "python_repl", Text: "exit 0"})
	run(20)
	before := len(built.Manifest.Folds)
	built = step(first)
	if len(built.Manifest.Folds) <= before {
		t.Fatal("later packets were not folded")
	}
	if err = db.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}

	// A later request replaces it: verbatim in the tail first, then carried.
	later := add(store.Message{Role: "user", Text: "Now the next step \u2713", Source: store.Source{Kind: "owner"}})[0]
	if built = step(0); strings.Contains(built.System, "# Latest request") {
		t.Fatal("an older request shown while a later one is verbatim")
	}
	if err = db.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	run(20)
	if built = step(later); !strings.Contains(fmt.Sprint(built.History), "Now the next step \u2713") {
		t.Fatal("later request not carried verbatim")
	}
}

// A request whose body cannot be told apart from host text is never folded.
func TestBuildStepKeepsRequestWithoutBody(t *testing.T) {
	ctx := context.Background()
	s, id, _ := residentStore(t, 0)
	request, err := s.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "no header " + strings.Repeat("q", 20000), Source: store.Source{Kind: "owner", Via: "slack", Relation: "owner"}}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if _, err = s.AppendBatch(ctx, id, []store.Message{{Role: "assistant", Text: fmt.Sprintf("Step %d. ", i) + strings.Repeat("n", 900)}}); err != nil {
			t.Fatal(err)
		}
	}
	m := residentManager(t, s, func(context.Context, string) (string, error) { return "I folded this.", nil })
	if _, err = m.BuildStep(ctx, id, "base", residentSettings()); !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v", err)
	}
	if _, err := s.FoldAt(ctx, id, 1, request[0]); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("request without a body folded: %v", err)
	}
}

// The fold cap is stated and enforced in UTF-8 bytes, not characters.
func TestFoldCapCountsUTF8Bytes(t *testing.T) {
	ctx := context.Background()
	settings := residentSettings()
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{strings.Repeat("\u00e9", settings.FoldTokens/2), true},
		{strings.Repeat("\u00e9", settings.FoldTokens/2) + "x", false},
	} {
		s, id, ids := residentStore(t, 12)
		m := residentManager(t, s, func(context.Context, string) (string, error) { return tc.text, nil })
		_, err := m.BuildStep(ctx, id, "base", settings)
		if tc.ok != (err == nil) {
			t.Fatalf("%d bytes, %d characters: %v", len(tc.text), len([]rune(tc.text)), err)
		}
		if !tc.ok && !strings.Contains(err.Error(), fmt.Sprintf("has %d UTF-8 bytes, over the %d allowed", len(tc.text), settings.FoldTokens)) {
			t.Fatalf("got %v", err)
		}
		if _, err := s.FoldAt(ctx, id, 1, ids[0]); tc.ok == errors.Is(err, store.ErrNotFound) {
			t.Fatalf("fold stored=%v for %d bytes", !tc.ok, len(tc.text))
		}
	}
	if FoldOutputLimit(ctx) != 0 {
		t.Fatal("an ordinary call has a fold allowance")
	}
}
