package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// recall.summaries with a period lists folds only, and next replayed
// unchanged from another chat keeps the conversation, page size and
// filters; a memory none child replaying it is refused. The plain listing
// stays as it was.
func TestRecallSummariesPeriodPagesWithFilters(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{Store: db, Tasks: &tasks.Service{}}
	resident, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.PutState(ctx, "model/"+child, json.RawMessage(`{"model":"m","thinking":"","memory":"none"}`)); err != nil {
		t.Fatal(err)
	}
	ids, err := db.AppendBatch(ctx, resident, []store.Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: "b"}, {Role: "user", Text: "c"}, {Role: "assistant", Text: "d"}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i += 2 {
		if _, err = db.AddFold(ctx, store.SummaryRecord{ConversationID: resident, FromID: ids[i], ThroughID: ids[i+1], Text: strings.Repeat("x", 1500), Model: "p/m", CreatedNS: 1, Level: 1}, 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.AddSummary(ctx, store.SummaryRecord{ConversationID: resident, FromID: ids[0], ThroughID: ids[3], Text: "cumulative", CreatedNS: 1}, nil); err != nil {
		t.Fatal(err)
	}
	call := func(caller string, args json.RawMessage) (map[string]json.RawMessage, error) {
		t.Helper()
		out, err := e.recallCapability(ctx, caller, "recall.summaries", args)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(args), `"max_bytes":2048`) && len(out) > 2048 {
			t.Fatalf("page encodes to %d bytes", len(out))
		}
		var page map[string]json.RawMessage
		if err = json.Unmarshal(out, &page); err != nil {
			t.Fatal(err)
		}
		return page, nil
	}
	plain, err := call(resident, json.RawMessage(`{}`))
	if _, ok := plain["folded_through"]; err != nil || ok || strings.Count(string(plain["summaries"]), `"id"`) != 3 {
		t.Fatalf("plain listing %s %v", plain, err)
	}
	now := time.Now()
	args, _ := json.Marshal(map[string]any{"conversation": resident, "since": now.Add(-time.Hour).Format(time.RFC3339), "until": now.Add(time.Hour).Format(time.RFC3339), "level": 1, "max_bytes": 2048})
	var seen []int64
	for pages := 0; ; pages++ {
		page, err := call(ordinary, args)
		if err != nil || pages > 4 {
			t.Fatalf("page %d: %v", pages, err)
		}
		var views []store.SummaryView
		if err = json.Unmarshal(page["summaries"], &views); err != nil {
			t.Fatal(err)
		}
		for _, v := range views {
			if v.ConversationID != resident || v.Level != 1 || v.FromAt == nil || v.ThroughAt == nil {
				t.Fatalf("view %+v", v)
			}
			if v.TextOffset == 0 {
				seen = append(seen, v.FromID)
			}
		}
		if string(page["folded_through"]) == "null" {
			t.Fatal("folded_through missing")
		}
		if string(page["next"]) == "null" {
			break
		}
		args = page["next"]
		var next map[string]any
		if err = json.Unmarshal(args, &next); err != nil {
			t.Fatal(err)
		}
		if next["conversation"] != resident || next["max_bytes"] != 2048.0 || next["since"] == nil || next["until"] == nil || next["level"] != 1.0 {
			t.Fatalf("next lost an argument: %s", args)
		}
		if _, err = call(child, args); err == nil || !strings.Contains(err.Error(), "memory none") {
			t.Fatalf("memory none child replayed next: %v", err)
		}
	}
	if len(seen) != 2 || seen[0] != ids[0] || seen[1] != ids[2] {
		t.Fatalf("folds %v", seen)
	}
	future, err := call(resident, json.RawMessage(fmt.Sprintf(`{"since":%q}`, now.Add(time.Hour).Format(time.RFC3339))))
	if err != nil || string(future["summaries"]) != "[]" {
		t.Fatalf("future period %s %v", future, err)
	}
	for _, bad := range []string{`{"since":"yesterday"}`, `{"since":"2026-03-02T00:00:00Z","until":"2026-03-01T00:00:00Z"}`, `{"level":0}`, `{"level":-2}`} {
		if _, err := call(resident, json.RawMessage(bad)); err == nil || !strings.Contains(err.Error(), "recall.summaries:") {
			t.Fatalf("%s accepted: %v", bad, err)
		}
	}
}
