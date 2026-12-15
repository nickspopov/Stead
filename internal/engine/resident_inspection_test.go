package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
