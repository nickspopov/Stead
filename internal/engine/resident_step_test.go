package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
)

type stepMemory struct {
	mu       sync.Mutex
	revision string
}

func (m *stepMemory) Snapshot(context.Context) (memory.Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return memory.Snapshot{Revision: m.revision, Text: "root memory"}, nil
}

func (m *stepMemory) set(revision string) {
	m.mu.Lock()
	m.revision = revision
	m.mu.Unlock()
}

// residentStepEngine opens an engine with a Python kernel and a context
// manager on the store at path.
func residentStepEngine(t *testing.T, path string, mem *stepMemory, p provider.Client, summarize contextmanager.SummarizeFunc) *Engine {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: p, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test", System: "review"}}
	if e.Context, err = contextmanager.New(mem, db, summarize, contextmanager.Config{ContextTokens: 12000, ReservedOutputTokens: 200, SafetyTokens: 100, SummaryBytes: 300, Model: "test/test"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	return e
}

// accepted returns the Resident's accepted projection, nil when none.
func accepted(t *testing.T, e *Engine, id string) (json.RawMessage, contextmanager.Manifest) {
	t.Helper()
	raw, err := e.Store.GetState(context.Background(), "context:projection:"+id)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Manifest contextmanager.Manifest `json:"manifest"`
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
	}
	return raw, p.Manifest
}

func inputID(t *testing.T, e *Engine, id, text string) int64 {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && strings.HasPrefix(messages[i].Text, text) {
			return messages[i].ID
		}
	}
	t.Fatalf("no input %q", text)
	return 0
}

func lastID(ids []int64) int64 {
	if len(ids) == 0 {
		return 0
	}
	return ids[len(ids)-1]
}

func runStatus(t *testing.T, e *Engine, id string) string {
	t.Helper()
	_, status, err := e.Store.LatestRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// A failed or steered completion leaves the accepted layout as it was; an
// answer commits the layout it was built on, with the memory revision it saw.
func TestResidentStepAcceptsLayoutOnlyWithAValidStep(t *testing.T) {
	ctx := context.Background()
	mem := &stepMemory{revision: "rev-1"}
	var e *Engine
	var id string
	var reply func(provider.Request) (provider.Result, error)
	e = residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), mem, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		return reply(r)
	}), nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}

	reply = func(provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("provider failed (provider_failed): down")
	}
	if _, err = e.Respond(ctx, id, "first"); err == nil {
		t.Fatal("provider failure not returned")
	}
	if raw, _ := accepted(t, e, id); raw != nil || runStatus(t, e, id) != "failed" {
		t.Fatalf("failed step accepted a layout: %s, run %s", raw, runStatus(t, e, id))
	}

	reply = func(provider.Request) (provider.Result, error) {
		if raw, _ := accepted(t, e, id); raw != nil {
			t.Errorf("layout accepted before the step: %s", raw)
		}
		mem.set("rev-2") // another conversation commits memory during the call
		return provider.Result{Text: "answer", Usage: &provider.Usage{Input: 500, CacheRead: 500}}, nil
	}
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	before, manifest := accepted(t, e, id)
	if manifest.MemorySHA != "rev-1" || lastID(manifest.HistoryIDs) != inputID(t, e, id, "second") || manifest.HistoryIDs[0] != inputID(t, e, id, "first") {
		t.Fatalf("accepted manifest %+v", manifest)
	}

	calls := 0
	reply = func(r provider.Request) (provider.Result, error) {
		calls++
		if raw, _ := accepted(t, e, id); string(raw) != string(before) {
			t.Errorf("call %d: steered completion changed the layout: %s", calls, raw)
		}
		if calls == 1 {
			return provider.Result{Text: "discard", Usage: &provider.Usage{Input: 900000}}, nil
		}
		return provider.Result{Text: "answer", Usage: &provider.Usage{Input: 510, CacheWrite: 505}}, nil
	}
	steers := 0
	next := func(_ context.Context, _ string, final bool) (bool, error) {
		if final && steers == 0 {
			steers++
			return true, nil
		}
		return false, nil
	}
	if _, err = e.respondSteered(ctx, id, "third", nil, nil, "", next); err != nil {
		t.Fatal(err)
	}
	if _, manifest = accepted(t, e, id); calls != 2 || manifest.Resolution.PromptTokens != 1015 || manifest.Budget.Level() > 10000 || manifest.MemorySHA != "rev-2" || lastID(manifest.HistoryIDs) != inputID(t, e, id, "third") {
		t.Fatalf("after steer: calls %d manifest %+v", calls, manifest)
	}
}

// A tool packet commits its layout before execution; a Resident stopped
// during the call runs the admitted packet, takes no second step, and after
// reopen continues from that layout without replaying the cell.
func TestResidentToolPacketCommitsLayoutStopsAndReopens(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	marker := filepath.Join(dir, "marker")
	cell := "open(" + jsonString(marker) + ", 'a').write('x')"
	mem := &stepMemory{revision: "rev-1"}
	var e *Engine
	var id string
	var requests []provider.Request
	var reply func(int, provider.Request) (provider.Result, error)
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		return reply(len(requests), r)
	})
	e = residentStepEngine(t, path, mem, p, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}

	reply = func(n int, _ provider.Request) (provider.Result, error) {
		if n == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c1", cell)}}, nil
		}
		if _, manifest := accepted(t, e, id); lastID(manifest.HistoryIDs) != inputID(t, e, id, "one") {
			t.Errorf("tool packet did not commit its layout: %+v", manifest)
		}
		return provider.Result{Text: "done"}, nil
	}
	if _, err = e.Respond(ctx, id, "one"); err != nil || len(requests) != 2 {
		t.Fatalf("tool turn: %v after %d requests", err, len(requests))
	}

	reply = func(int, provider.Request) (provider.Result, error) {
		if err := e.Store.TransitionResident(ctx, id, 1, store.ResidentOn, store.ResidentStopping); err != nil {
			t.Error(err)
		}
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c2", cell)}}, nil
	}
	if _, err = e.Respond(ctx, id, "two"); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("stopping turn: %v", err)
	}
	if len(requests) != 3 || runStatus(t, e, id) != "cancelled" {
		t.Fatalf("stopping took a second step: %d requests, run %s", len(requests), runStatus(t, e, id))
	}
	if data, _ := os.ReadFile(marker); string(data) != "xx" {
		t.Fatalf("admitted packet executions %q", data)
	}
	_, stopped := accepted(t, e, id)
	if lastID(stopped.HistoryIDs) != inputID(t, e, id, "two") {
		t.Fatalf("stopped packet layout %+v", stopped)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Close(); err != nil {
		t.Fatal(err)
	}

	e = residentStepEngine(t, path, mem, p, nil)
	for _, step := range [][2]string{{store.ResidentStopping, store.ResidentOff}, {store.ResidentOff, store.ResidentOn}} {
		if err = e.Store.TransitionResident(ctx, id, 1, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	reply = func(_ int, r provider.Request) (provider.Result, error) {
		results := 0
		for _, m := range r.Messages {
			if m.Role == "tool" && m.ToolCallID == "c2" {
				results++
				if strings.Contains(m.Text, "interrupted") {
					t.Errorf("executed cell reported as interrupted: %s", m.Text)
				}
			}
		}
		if results != 1 {
			t.Errorf("c2 results after reopen: %d", results)
		}
		return provider.Result{Text: "back"}, nil
	}
	if _, err = e.Respond(ctx, id, "three"); err != nil || len(requests) != 4 {
		t.Fatalf("reopened turn: %v after %d requests", err, len(requests))
	}
	if data, _ := os.ReadFile(marker); string(data) != "xx" {
		t.Fatalf("cell replayed after reopen: %q", data)
	}
	if _, manifest := accepted(t, e, id); manifest.HistoryIDs[0] != stopped.HistoryIDs[0] || lastID(manifest.HistoryIDs) != inputID(t, e, id, "three") {
		t.Fatalf("reopened layout %+v, stopped %+v", manifest, stopped)
	}
}

func jsonString(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

// A provider overflow folds for the retry only: the retry is strictly smaller
// than the rejected request, keeps the protected head and the newest window
// raw and shows the fold as a quoted memory in the history. A failed retry
// accepts nothing, and the next overflow reuses the prepared fold.
func TestResidentOverflowFoldsOnlyWithTheAcceptedRetry(t *testing.T) {
	ctx := context.Background()
	mem := &stepMemory{revision: "rev-1"}
	var prompts []string
	summarize := func(_ context.Context, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		return "I talked about the seeds.", nil
	}
	var requests []provider.Request
	var reply func() (provider.Result, error)
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), mem, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		return reply()
	}), summarize)
	id := "resident-1"
	settings := store.ResidentSettings{BudgetTokens: 8000, TailTokens: 400, SegmentTokens: 3000, FoldTokens: 500}
	err := e.Store.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings)
	if err != nil {
		t.Fatal(err)
	}
	seedExchanges(t, e, id, 10, 300)
	first, newest := inputID(t, e, id, "seed-0 "), inputID(t, e, id, "seed-9 ")
	answers := []error{errors.New("provider failed (context_overflow): too long"), errors.New("provider failed (provider_failed): down")}
	reply = func() (provider.Result, error) {
		if len(answers) == 0 {
			return provider.Result{Text: "fine"}, nil
		}
		err := answers[0]
		answers = answers[1:]
		return provider.Result{}, err
	}
	if _, err = e.Respond(ctx, id, "first"); err == nil || !strings.Contains(err.Error(), "down") {
		t.Fatalf("failed retry: %v", err)
	}
	if raw, _ := accepted(t, e, id); raw != nil {
		t.Fatalf("failed retry accepted a layout: %s", raw)
	}
	folds, err := e.Store.ResidentFolds(ctx, id)
	if err != nil || len(folds) != 1 || len(prompts) != 1 {
		t.Fatalf("prepared folds %+v %v after %d summaries", folds, err, len(prompts))
	}
	fold := folds[0]
	if covered := messagesIn(t, e, id, fold.FromID, fold.ThroughID); fold.Level != 1 || fold.FromID <= first || fold.ThroughID >= newest || covered < 4 {
		t.Fatalf("fold %+v of %d messages: not a segment between the head [m%d] and the newest window [m%d]", fold, covered, first, newest)
	}
	if len(requests) != 2 || requestSize(t, requests[1]) >= requestSize(t, requests[0]) || !hasFoldPair(requests[1], fold) {
		t.Fatalf("retry is not a smaller layout with the fold: %d requests", len(requests))
	}

	requests = nil
	answers = []error{errors.New("provider failed (context_overflow): too long")}
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	_, manifest := accepted(t, e, id)
	if len(manifest.Folds) != 1 || manifest.Folds[0] != fold.ID || manifest.SummaryThrough != fold.ThroughID || manifest.HistoryIDs[0] != first || lastID(manifest.HistoryIDs) != inputID(t, e, id, "second") {
		t.Fatalf("accepted manifest %+v, prepared fold %+v", manifest, fold)
	}
	for _, shown := range manifest.HistoryIDs {
		if shown >= fold.FromID && shown <= fold.ThroughID {
			t.Fatalf("folded [m%d] also shown raw: %+v", shown, manifest)
		}
	}
	if len(prompts) != 1 || len(requests) != 2 || requestSize(t, requests[1]) >= requestSize(t, requests[0]) {
		t.Fatalf("second overflow: %d summaries, %d requests", len(prompts), len(requests))
	}
}

// seedExchanges appends n closed owner exchanges "seed-<i> " with a body of
// size bytes, each answered "noted".
func seedExchanges(t *testing.T, e *Engine, id string, n, size int) {
	t.Helper()
	for i := range n {
		for _, m := range []store.Message{{Role: "user", Text: fmt.Sprintf("seed-%d %s", i, strings.Repeat("q", size)), Source: store.Source{Kind: "owner"}}, {Role: "assistant", Text: "noted"}} {
			if err := e.Store.Append(context.Background(), id, m); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// messagesIn counts the stored messages of id from from through through.
func messagesIn(t *testing.T, e *Engine, id string, from, through int64) int {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range messages {
		if m.ID >= from && m.ID <= through {
			n++
		}
	}
	return n
}

func requestSize(t *testing.T, r provider.Request) int {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

// hasFoldPair reports whether r shows fold f in its history as a host memory
// notice followed by the assistant's quote, and not in the system prompt.
func hasFoldPair(r provider.Request, f store.SummaryRecord) bool {
	if strings.Contains(r.System, f.Text) {
		return false
	}
	notice := fmt.Sprintf("[host memory] Fold [F%d] ", f.ID)
	for i, m := range r.Messages[:max(0, len(r.Messages)-1)] {
		next := r.Messages[i+1]
		if m.Role == "user" && strings.HasPrefix(m.Text, notice) && next.Role == "assistant" && strings.Contains(next.Text, f.Text) {
			return true
		}
	}
	return false
}

func TestResidentRefusesExplicitCompaction(t *testing.T) {
	ctx := context.Background()
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "ok"}, nil
	}), nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.requestCompaction(ctx, id, ""); err == nil || !strings.Contains(err.Error(), "Resident") {
		t.Fatalf("resident compaction request: %v", err)
	}
	if raw, err := e.Store.GetState(ctx, CompactionPendingPrefix+id); err != nil || len(raw) != 0 {
		t.Fatalf("resident request recorded: %s %v", raw, err)
	}
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.requestCompaction(ctx, root, ""); err != nil {
		t.Fatal(err)
	}
}

// A selection change during a Resident run takes effect at the next run: the
// run's folds use the admitted model, its window and the fold allowance, and
// a retry answer discarded by steering still leaves the run folding.
func TestResidentRunFoldsWithTheAdmittedModel(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	var requests []provider.Request
	var reply func(provider.Request) (provider.Result, error)
	e := &Engine{Store: db, Memory: compactionMemory(t), Config: Config{Provider: "anthropic", Model: "model-a", System: "review"},
		Models:        []provider.Model{{Provider: "anthropic", ID: "model-a", ContextWindow: 40000}, {Provider: "anthropic", ID: "model-b", ContextWindow: 60000}},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Provider: reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
			requests = append(requests, r)
			return reply(r)
		})}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	if err = e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	settings := store.ResidentSettings{BudgetTokens: 8000, TailTokens: 400, SegmentTokens: 3000, FoldTokens: 500}
	resident, err := e.Sessions.CreateResident(ctx, sessions.CreateOptions{Name: "resident", CWD: t.TempDir()}, settings)
	if err != nil {
		t.Fatal(err)
	}
	id := resident.ID
	seedExchanges(t, e, id, 10, 300)
	foreground := 0
	reply = func(r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return provider.Result{Text: "I talked about the seeds.", ServedModel: "served-a"}, nil
		}
		foreground++
		if foreground == 1 {
			if _, err := e.Sessions.SetSelection(ctx, id, sessions.Selection{Provider: "anthropic", Model: "model-b"}); err != nil {
				t.Error(err)
			}
			return provider.Result{}, errors.New("provider failed (context_overflow): too long")
		}
		return provider.Result{Text: "answer"}, nil
	}
	steers := 0
	next := func(_ context.Context, _ string, final bool) (bool, error) {
		if final && steers == 0 {
			steers++
			return true, nil
		}
		return false, nil
	}
	if _, err = e.respondSteered(ctx, id, "first", nil, nil, "", next); err != nil {
		t.Fatal(err)
	}
	var sent []provider.Request
	summaries := 0
	for _, r := range requests {
		if r.Purpose != "summary" {
			sent = append(sent, r)
		}
		if r.Model != "model-a" {
			t.Errorf("%s request during the run used %s", r.Purpose, r.Model)
		}
		if r.Purpose == "summary" {
			summaries++
			if r.MaxOutputTokens == nil || *r.MaxOutputTokens != settings.FoldTokens {
				t.Errorf("fold output allowance %v, want %d", r.MaxOutputTokens, settings.FoldTokens)
			}
		}
	}
	if summaries == 0 || foreground != 3 || steers != 1 {
		t.Fatalf("%d summaries, %d foreground calls, %d steers", summaries, foreground, steers)
	}
	_, manifest := accepted(t, e, id)
	if len(manifest.Folds) == 0 || manifest.Budget.ContextTokens != 40000 || lastID(manifest.HistoryIDs) != inputID(t, e, id, "first") {
		t.Fatalf("steered retry accepted no fold: %+v", manifest)
	}
	if requestSize(t, sent[1]) >= requestSize(t, sent[0]) {
		t.Fatalf("overflow retry not smaller: %d then %d bytes", requestSize(t, sent[0]), requestSize(t, sent[1]))
	}
	fold, err := e.Store.Summary(ctx, manifest.Folds[0])
	if err != nil || fold.Level != 1 || fold.FromID <= inputID(t, e, id, "seed-0 ") || fold.Model != "anthropic/model-a→served-a" || !hasFoldPair(sent[2], fold) {
		t.Fatalf("fold %+v %v", fold, err)
	}

	requests = nil
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].Model != "model-b" {
		t.Fatalf("next run requests %+v", requests)
	}
}

func (*stepMemory) ChangesAt(ctx context.Context, from, to string) (memory.Changes, error) {
	return memory.Changes{From: from, To: to}, ctx.Err()
}
