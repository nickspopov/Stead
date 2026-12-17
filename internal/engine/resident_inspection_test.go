package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func fileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	h := sha256.New()
	for _, suffix := range []string{"", "-wal", "-journal"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		h.Write(data)
	}
	return [32]byte(h.Sum(nil))
}

func TestResidentInspectionReadsOffWithoutWriting(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := residentStepEngine(t, path, &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	if _, err := e.ResidentInspection(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no Resident: %v", err)
	}
	if _, err := e.Store.ResidentID(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("inspection created a Resident: %v", err)
	}
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := e.ResidentInspection(ctx)
	if err != nil || empty.Context != nil || empty.Activity.LastRun != nil || len(empty.Runs) != 0 || len(empty.FoldUsage) != 0 || empty.Prewarm != "unsupported" {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	results = []provider.Result{{Text: "private answer"}}
	if _, err = e.RespondInput(ctx, id, "", "private question"); err != nil {
		t.Fatal(err)
	}
	usage := provider.Usage{Input: 9, Output: 1, TotalTokens: 10}
	for _, u := range []*provider.Usage{&usage, nil} {
		if err = e.recordFoldUsage(ctx, id, "p/m", false, time.Second, u, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err = e.recordFoldUsage(ctx, id, "p/m", true, time.Second, nil, errors.New("down")); err != nil {
		t.Fatal(err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	calls, before := len(requests), fileDigest(t, path)
	in, err := e.ResidentInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := e.ResidentInspectionRuns(ctx, in.Runs[0].Cursor+1)
	if err != nil {
		t.Fatal(err)
	}
	folds, err := e.ResidentInspectionFolds(ctx, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != calls || fileDigest(t, path) != before {
		t.Fatal("inspection while Off called the model or wrote the store")
	}
	if in.Status.Mode != store.ResidentOff || in.Context == nil || len(in.Context.HistoryIDs) == 0 || len(in.Runs) != 1 || in.Runs[0].Status != "completed" ||
		in.Activity.LastRun == nil || len(runs.Runs) != 1 || runs.ID != id || folds.ID != id || len(folds.Folds) != 0 {
		t.Fatalf("Off inspection %+v runs %+v", in, runs.Runs)
	}
	phases := map[string]ResidentFoldUsage{}
	for _, u := range in.FoldUsage {
		phases[u.Phase+" "+u.Model] = u
	}
	if inline, bg := phases["inline p/m"], phases["background p/m"]; inline.Calls != 2 || inline.UnknownUsage != 1 || inline.Tokens.Input != 9 || bg.Calls != 1 || bg.UnknownUsage != 1 || bg.Errors != 1 {
		t.Fatalf("fold usage %+v", in.FoldUsage)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private") {
		t.Fatalf("inspection carries text: %s", raw)
	}
}

func TestResidentSpansKeepVerbatimMessagesBetweenFolds(t *testing.T) {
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
	ids, err := db.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: "b"}, {Role: "user", Text: "c"}, {Role: "assistant", Text: "d"},
		{Role: "user", Text: "e"}, {Role: "assistant", Text: "f"}, {Role: "user", Text: "g"}, {Role: "assistant", Text: "h"}})
	if err != nil {
		t.Fatal(err)
	}
	var folds []int64
	for _, r := range [][2]int{{2, 3}, {5, 6}} {
		fold, err := db.AddFold(ctx, store.SummaryRecord{ConversationID: id, FromID: ids[r[0]], ThroughID: ids[r[1]], Text: "fold", Model: "p/m", CreatedNS: 1, Level: 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		folds = append(folds, fold.ID)
	}
	e := &Engine{Store: db}
	spans, err := e.residentSpans(ctx, contextmanager.Manifest{HistoryIDs: []int64{ids[0], ids[1], ids[4], ids[7]}, Folds: folds, SummaryThrough: ids[6]})
	if err != nil {
		t.Fatal(err)
	}
	want := []ResidentSpan{{FromID: ids[0], ThroughID: ids[1], Messages: 2}, {FromID: ids[2], ThroughID: ids[3], Fold: folds[0], Level: 1},
		{FromID: ids[4], ThroughID: ids[4], Messages: 1}, {FromID: ids[5], ThroughID: ids[6], Fold: folds[1], Level: 1}, {FromID: ids[7], ThroughID: ids[7], Messages: 1}}
	if !reflect.DeepEqual(spans, want) {
		t.Fatalf("spans %+v, want %+v", spans, want)
	}
}

func TestResidentInspectionUsesTokenUnits(t *testing.T) {
	ctx := t.Context()
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "a"}, nil, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		policy    int
		basis     string
		prompt    int
		want      int
		wantBasis string
	}{{0, "bytes", 0, 1229, "bytes"}, {1, "bytes", 0, 1229, "bytes"}, {1, "usage", 0, 3229, "usage"}, {1, "calibrated", 0, 3229, "calibrated"},
		{1, "bytes", 2000, 2000, "reported"}, {1, "usage", 2000, 2000, "reported"}} {
		m := contextmanager.Manifest{BuiltNS: 1, LayoutPolicy: tc.policy, Budget: contextmanager.Budget{EstimateBasis: tc.basis, EstimatedInputTokens: 3229, ByteInputTokens: 3229, MediaTokens: 229}}
		if tc.policy > 0 {
			m.Resolution = &contextmanager.ResolutionState{PromptTokens: tc.prompt}
		}
		value, _ := json.Marshal(map[string]any{"manifest": m})
		if err = e.Store.PutState(ctx, "context:projection:"+id, value); err != nil {
			t.Fatal(err)
		}
		view, err := e.ContextInspection(ctx, id)
		if err != nil || view.Current.Budget.EstimatedInputTokens != tc.want || view.Current.Budget.EstimateBasis != tc.wantBasis || view.LastManifest.Budget != view.Current.Budget {
			t.Fatalf("%+v: %v %+v", tc, err, view)
		}
		board, err := e.ResidentInspection(ctx)
		if err != nil || board.Context == nil || board.Context.Budget != view.Current.Budget {
			t.Fatalf("%+v: board %v %+v", tc, err, board.Context)
		}
		original, err := e.Context.LastManifest(ctx, id)
		if err != nil || original.Budget != m.Budget {
			t.Fatal("inspection altered anchor")
		}
	}
}

// Every inspection reports the provider count of the last accepted step: a
// failed step, Off and a restart keep it; an accepted step without usage
// falls back to its token estimate.
func TestResidentInspectionReportsAcceptedPromptTokens(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	var reply func() (provider.Result, error)
	p := reviewProvider(func(context.Context, provider.Request) (provider.Result, error) { return reply() })
	e := residentStepEngine(t, path, &stepMemory{revision: "rev-1"}, p, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check := func(e *Engine, tokens int, basis string) {
		t.Helper()
		view, err := e.ContextInspection(ctx, id)
		if err != nil || view.Current.Budget.EstimatedInputTokens != tokens || view.Current.Budget.EstimateBasis != basis {
			t.Fatalf("context.inspect %+v %v, want %d %s", view.Current.Budget, err, tokens, basis)
		}
		board, err := e.ResidentInspection(ctx)
		if err != nil || board.Context == nil || board.Context.Budget != view.Current.Budget {
			t.Fatalf("board %v %+v", err, board.Context)
		}
	}

	reply = func() (provider.Result, error) {
		return provider.Result{Text: "answer", Usage: &provider.Usage{Input: 1000, CacheRead: 10, CacheWrite: 5}}, nil
	}
	if _, err = e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	check(e, 1015, "reported")

	reply = func() (provider.Result, error) {
		return provider.Result{}, errors.New("provider failed (provider_failed): down")
	}
	if _, err = e.Respond(ctx, id, "second"); err == nil {
		t.Fatal("provider failure not returned")
	}
	check(e, 1015, "reported")

	status := controlStatus(t, e)
	if _, err = e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: status.Epoch, Mode: store.ResidentOff, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	waitControl(t, e, func(s ResidentControlStatus) bool { return s.Mode == store.ResidentOff && !s.Finishing })
	check(e, 1015, "reported")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := residentStepEngine(t, path, &stepMemory{revision: "rev-1"}, p, nil)
	check(restarted, 1015, "reported")
	status = controlStatus(t, restarted)
	if _, err = restarted.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: status.Epoch, Mode: store.ResidentOn}); err != nil {
		t.Fatal(err)
	}
	reply = func() (provider.Result, error) { return provider.Result{Text: "answer"}, nil }
	if _, err = restarted.Respond(ctx, id, "third"); err != nil {
		t.Fatal(err)
	}
	_, manifest := accepted(t, restarted, id)
	check(restarted, manifest.Budget.Level(), manifest.Budget.EstimateBasis)
	if manifest.Budget.EstimateBasis == "reported" {
		t.Fatal("unreported step kept the reported basis")
	}
}

// A count taken with transient notes or from another served model is shown
// but carries no model, so the next layout is not anchored on it.
func TestResidentUnanchoredUsageIsShownNotReused(t *testing.T) {
	ctx := t.Context()
	var served string
	var tokens int64
	var last provider.Request
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		last = r
		return provider.Result{Text: "answer", ServedModel: served, Usage: &provider.Usage{Input: tokens}}, nil
	})
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, p, nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e.Harness, err = harness.New(e.Store, nil); err != nil {
		t.Fatal(err)
	}
	step := func(input string, model string) {
		t.Helper()
		if _, err := e.Respond(ctx, id, input); err != nil {
			t.Fatal(err)
		}
		if _, m := accepted(t, e, id); m.Resolution == nil || m.Resolution.Model != model || m.Resolution.PromptTokens != int(tokens) {
			t.Fatalf("%s: receipt %+v", input, m.Resolution)
		}
		view, err := e.ContextInspection(ctx, id)
		if b := view.Current.Budget; err != nil || b.EstimatedInputTokens != int(tokens) || b.EstimateBasis != "reported" {
			t.Fatalf("%s: inspection %+v %v", input, b, err)
		}
	}
	tokens = 1000
	step("first", "test/test")
	served, tokens = "other", 1100
	step("second", "")
	view, err := e.Harness.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	// A one-token budget ends the goal after this step, without a continuation.
	if _, err = view.GoalCreate(ctx, "synthetic goal", 1, true); err != nil {
		t.Fatal(err)
	}
	served, tokens = "", 1200
	step("third", "")
	if text := last.Messages[len(last.Messages)-1].Text; !strings.Contains(text, "[host goal-status]") {
		t.Fatalf("no goal note in the request: %q", text)
	}
}
