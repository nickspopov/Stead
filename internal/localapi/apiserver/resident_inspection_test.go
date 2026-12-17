package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/store"
)

func TestResidentInspectionPagesRunsWithoutText(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	path := "/v1/profiles/" + localapi.DefaultProfile + "/resident/inspection"
	inspect := func(query string) (localapi.ResidentInspection, json.RawMessage, error) {
		var raw json.RawMessage
		err := d.client.Do(ctx, "GET", path+query, nil, &raw)
		var out localapi.ResidentInspection
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
		return out, raw, err
	}
	var apiErr *localclient.Error
	if _, _, err := inspect(""); !errors.As(err, &apiErr) || apiErr.Status != 404 || apiErr.Details["reason"] != localapi.ReasonNoResident {
		t.Fatalf("no Resident: %v", err)
	}
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := inspect(""); apiCode(err) != localapi.CodeUnsupported {
		t.Fatalf("without a context manager: %v", err)
	}
	// The test daemon composes no context manager; no run is in flight.
	if d.host.Engine.Context, err = contextmanager.New(d.host.Memory, db, nil, contextmanager.Config{ContextTokens: 12000, ReservedOutputTokens: 200, SafetyTokens: 100, SummaryBytes: 300, Model: "test/test"}); err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		run, _, err := db.StartResidentRunMessage(ctx, id, store.Message{Role: "user", Text: "private input", Source: store.Source{Kind: "owner", Via: "local"}}, "", 1, true)
		if err != nil {
			t.Fatal(err)
		}
		detail := "p/m in=10 out=2 cache_read=4"
		if i == 29 {
			detail = "p/m"
		}
		if err = db.RecordRunEvent(ctx, store.RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "ok", StartedNS: 1, FinishedNS: 2, Detail: detail}); err != nil {
			t.Fatal(err)
		}
		if err = db.FinishRun(ctx, run, "completed", &store.Message{Role: "assistant", Text: "private final"}); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.PutState(ctx, "resident/fold-usage/"+id+"/background/p/m", json.RawMessage(`{"calls":2,"cancelled":0,"errors":2,"unknownUsage":2,"durationNS":5,"tokens":{"input":0,"output":0,"totalTokens":0}}`)); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Format(time.DateOnly)
	if err = db.PutState(ctx, "resident/prewarm-usage/"+id, json.RawMessage(`{"day":"`+day+`","attempts":3,"hits":1,"errors":1,"cancelled":0,"unknown_usage":1,`+
		`"input":12,"cache_read":9000,"cache_write":0,"output":0,"last_at":"`+day+`T08:00:00Z","last_outcome":"unknown"}`)); err != nil {
		t.Fatal(err)
	}
	first, raw, err := inspect("")
	if err != nil {
		t.Fatal(err)
	}
	lastAt, _ := time.Parse(time.RFC3339, day+"T08:00:00Z")
	m := first.Maintenance
	if m == nil || m.PrewarmUsage != (localapi.InspectionPrewarmUsage{Day: day, Attempts: 3, Hits: 1, Errors: 1, UnknownUsage: 1, Input: 12, CacheRead: 9000, LastAt: m.PrewarmUsage.LastAt, LastOutcome: "unknown"}) ||
		m.PrewarmUsage.LastAt == nil || !m.PrewarmUsage.LastAt.Equal(lastAt) || m.PrewarmLimit != 0 || m.PrewarmNext != nil || !strings.Contains(string(raw), `"prewarm_next":null`) {
		t.Fatalf("prewarm maintenance %s", raw)
	}
	if strings.Contains(string(raw), "private") {
		t.Fatalf("inspection carries text: %s", raw)
	}
	if first.ResidentID != id || first.Lifecycle == nil || first.Lifecycle.Mode != "on" || first.Context != nil || first.Activity == nil || first.Activity.LastRun == nil ||
		first.Activity.LastInput == nil || first.Maintenance == nil || first.Maintenance.Prewarm != "unsupported" || first.Folds == nil || len(first.Folds.Items) != 0 {
		t.Fatalf("overview %s", raw)
	}
	if u := first.Maintenance.FoldUsage; len(u) != 1 || u[0].Phase != "background" || u[0].Model != "p/m" || u[0].ReportedCalls != 0 || u[0].Tokens != nil {
		t.Fatalf("unknown fold usage must not read as zero: %+v", u)
	}
	runs := first.Runs
	if len(runs.Items) != 25 || !runs.HasMore || runs.NextBefore == 0 {
		t.Fatalf("first page %d %t %d", len(runs.Items), runs.HasMore, runs.NextBefore)
	}
	missing := runs.Items[0]
	if missing.Usage.ReportedCalls != 0 || missing.Usage.CacheRead != nil || missing.ModelCalls != 1 || missing.Final == nil || missing.Final.Empty || missing.Inputs[0].Outcome != "replied" {
		t.Fatalf("newest run without usage %+v", missing)
	}
	if u := runs.Items[1].Usage; u.ReportedCalls != 1 || u.Input != 10 || u.CacheRead == nil || *u.CacheRead != 4 {
		t.Fatalf("reported usage %+v", u)
	}
	older, raw, err := inspect("?runs_before=" + strconv.FormatInt(runs.NextBefore, 10))
	if err != nil {
		t.Fatal(err)
	}
	if older.Lifecycle != nil || older.Activity != nil || older.Folds != nil || len(older.Runs.Items) != 5 || older.Runs.HasMore || older.Runs.NextBefore != 0 {
		t.Fatalf("second page %s", raw)
	}
	seen := map[string]bool{}
	for _, r := range append(runs.Items, older.Runs.Items...) {
		seen[r.RunID] = true
	}
	if len(seen) != 30 {
		t.Fatalf("pages cover %d runs", len(seen))
	}
	if folds, _, err := inspect("?folds_before=1"); err != nil || folds.Runs != nil || folds.Folds == nil || len(folds.Folds.Items) != 0 {
		t.Fatalf("folds page %+v %v", folds, err)
	}
	for _, query := range []string{"?runs_before=0", "?runs_before=x", "?folds_before=-1", "?runs_before=1&folds_before=1", "?runs_before="} {
		if _, _, err := inspect(query); apiCode(err) != localapi.CodeInvalidRequest {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

// The board and the context route report the same accepted budget in token
// units: a byte estimate once, a provider count as "reported".
func TestResidentInspectionBudgetMatchesContextRoute(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.host.Engine.Context, err = contextmanager.New(d.host.Memory, db, nil, contextmanager.Config{ContextTokens: 12000, ReservedOutputTokens: 200, SafetyTokens: 100, SummaryBytes: 300, Model: "test/test"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		prompt, want int
		basis        string
	}{{0, 1229, "bytes"}, {2000, 2000, "reported"}} {
		m := contextmanager.Manifest{BuiltNS: 1, LayoutPolicy: 1, Resolution: &contextmanager.ResolutionState{PromptTokens: tc.prompt},
			Budget: contextmanager.Budget{EstimateBasis: "bytes", EstimatedInputTokens: 3229, ByteInputTokens: 3229, MediaTokens: 229}}
		value, _ := json.Marshal(map[string]any{"manifest": m})
		if err = db.PutState(ctx, "context:projection:"+id, value); err != nil {
			t.Fatal(err)
		}
		var board localapi.ResidentInspection
		if err = d.client.Do(ctx, "GET", "/v1/profiles/"+localapi.DefaultProfile+"/resident/inspection", nil, &board); err != nil || board.Context == nil {
			t.Fatalf("board %+v %v", board.Context, err)
		}
		state, err := d.client.Context(ctx, id)
		if b := board.Context.Budget; err != nil || b.EstimatedInputTokens != tc.want || b.EstimateBasis != tc.basis ||
			state.Budget.EstimatedInputTokens != tc.want || state.Budget.EstimateBasis != tc.basis {
			t.Fatalf("%+v: board %+v context %+v %v", tc, b, state.Budget, err)
		}
	}
}
