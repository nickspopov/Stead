package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// An owner quote and a finished tool action folded into an accepted L1 or L2 leave
// the context after a restart, stay reachable through the Python recall
// capabilities, and the action is not repeated.
func TestResidentRecallsFoldedOwnerQuoteAfterRestart(t *testing.T) {
	for _, tc := range []struct{ level, segment int }{{1, 7000}, {2, 3000}} {
		t.Run(fmt.Sprintf("L%d", tc.level), func(t *testing.T) { checkFoldedQuote(t, tc.level, tc.segment) })
	}
}

func checkFoldedQuote(t *testing.T, level, segment int) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	marker := filepath.Join(dir, "marker")
	const quote = "Owner decision: plant ORCHID-7 on the north shelf before the first frost."
	const foldText = "I recorded a planting decision and ran one tool action for it."
	mem := &stepMemory{revision: "rev-1"}
	summarize := func(context.Context, string) (string, error) { return foldText, nil }
	var requests []provider.Request
	var reply func(provider.Request) (provider.Result, error)
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		return reply(r)
	})
	e := residentStepEngine(t, path, mem, p, summarize)
	id := "resident-1"
	settings := store.ResidentSettings{BudgetTokens: 8000, TailTokens: 400, SegmentTokens: segment, FoldTokens: 500, MergeFanIn: 2}
	if err := e.Store.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}

	// An opening exchange fills the protected head, so the quote is the
	// first message a fold may cover.
	head := []store.Message{{Role: "user", Text: "opening " + strings.Repeat("h", 1120), Source: store.Source{Kind: "owner"}}, {Role: "assistant", Text: "noted"}}
	if _, err := e.Store.AppendBatch(ctx, id, head); err != nil {
		t.Fatal(err)
	}
	calls := 0
	reply = func(provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("act", "open("+jsonString(marker)+", 'a').write('x')")}}, nil
		}
		return provider.Result{Text: "planted"}, nil
	}
	if _, err := e.Respond(ctx, id, quote); err != nil {
		t.Fatal(err)
	}
	quoteID := inputID(t, e, id, quote)
	messages, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var actionID int64
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID == "act" {
			actionID = m.ID
		}
	}
	if actionID == 0 {
		t.Fatal("missing tool result before folding")
	}
	seeds := 4
	if level == 2 {
		// Enough pressure for three L1 folds, so the planned fan-in 2 merge runs
		// and is selected, without depending on emergency merges.
		seeds = 20
	}
	for i := range seeds {
		for _, m := range []store.Message{{Role: "user", Text: fmt.Sprintf("seed-%d %s", i, strings.Repeat("q", 1800)), Source: store.Source{Kind: "owner"}}, {Role: "assistant", Text: "noted"}} {
			if err = e.Store.Append(ctx, id, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	overflowed := false
	reply = func(provider.Request) (provider.Result, error) {
		if !overflowed {
			overflowed = true
			return provider.Result{}, errors.New("provider failed (context_overflow): too long")
		}
		return provider.Result{Text: "fine"}, nil
	}
	if _, err = e.Respond(ctx, id, "next"); err != nil {
		t.Fatal(err)
	}
	_, manifest := accepted(t, e, id)
	fold, err := e.Store.FoldAt(ctx, id, level, quoteID)
	if err != nil || len(manifest.Folds) == 0 || manifest.Folds[0] != fold.ID || fold.ThroughID < actionID {
		t.Fatalf("fold %+v %v, manifest %+v, action [m%d]", fold, err, manifest, actionID)
	}
	for _, shown := range manifest.HistoryIDs {
		if shown >= quoteID && shown <= fold.ThroughID {
			t.Fatalf("folded [m%d] also shown raw: %+v", shown, manifest)
		}
	}
	copies := make([]store.Message, 60)
	for i := range copies {
		copies[i] = store.Message{Role: "assistant", Text: fmt.Sprintf("echo %d: ORCHID-7 was mentioned", i)}
	}
	if _, err = e.Store.AppendBatch(ctx, id, copies); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Close(); err != nil {
		t.Fatal(err)
	}

	e = residentStepEngine(t, path, mem, p, summarize)
	requests = nil
	cell := `import json, stead
print(json.dumps({
    "summaries": stead.recall.summaries(),
    "plain": [h["message_id"] for h in stead.recall.search("ORCHID-7", limit=50)],
    "owner": stead.recall.search("ORCHID-7", source={"kind": "owner"}, page=True),
}))`
	var found struct {
		Summaries store.SummaryPage   `json:"summaries"`
		Plain     []int64             `json:"plain"`
		Owner     store.RecallHitPage `json:"owner"`
	}
	var read store.RecallMessage
	reply = func(r provider.Request) (provider.Result, error) {
		switch len(requests) {
		case 1:
			if strings.Contains(r.System, quote) || !hasFoldPair(r, fold) || !strings.HasPrefix(r.Messages[0].Text, "opening ") {
				t.Errorf("first request after restart: quote in system, fold not a history memory or head not raw")
			}
			for _, m := range r.Messages {
				if strings.Contains(m.Text, quote) {
					t.Errorf("first request after restart shows the original: %+v", m)
				}
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("find", cell)}}, nil
		case 2:
			decodeCell(t, r, "find", &found)
			if len(found.Owner.Hits) != 1 {
				t.Fatalf("owner hits %+v", found.Owner.Hits)
			}
			code := fmt.Sprintf("import json, stead\nprint(json.dumps(stead.recall.read(%d)))", found.Owner.Hits[0].MessageID)
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("read", code)}}, nil
		default:
			var page struct {
				Messages []store.RecallMessage `json:"messages"`
			}
			decodeCell(t, r, "read", &page)
			if len(page.Messages) == 1 {
				read = page.Messages[0]
			}
			return provider.Result{Text: "ORCHID-7, north shelf"}, nil
		}
	}
	if _, err = e.Respond(ctx, id, "What did I decide to plant?"); err != nil || len(requests) != 3 {
		t.Fatalf("recall turn: %v after %d requests", err, len(requests))
	}

	var record *store.SummaryView
	for i, s := range found.Summaries.Summaries {
		if s.ID == fold.ID {
			record = &found.Summaries.Summaries[i]
		}
	}
	if record == nil || record.Level != level || record.FromID != quoteID || record.ThroughID != fold.ThroughID || record.ThroughID < actionID {
		t.Fatalf("summaries %+v, fold %+v", found.Summaries, fold)
	}
	for _, h := range found.Plain {
		if h == quoteID {
			t.Fatalf("plain search reached the quote behind %d copies", len(copies))
		}
	}
	if len(found.Plain) != 50 {
		t.Fatalf("plain search hits %d", len(found.Plain))
	}
	if h := found.Owner.Hits[0]; h.MessageID != quoteID || h.Source == nil || h.Source.Kind != "owner" {
		t.Fatalf("owner hit %+v, quote [m%d]", h, quoteID)
	}
	if read.ID != quoteID || read.Content != quote || read.Source == nil || read.Source.Kind != "owner" {
		t.Fatalf("read %+v, quote [m%d]", read, quoteID)
	}
	if data, _ := os.ReadFile(marker); string(data) != "x" {
		t.Fatalf("tool action executions %q", data)
	}
}

// decodeCell decodes the JSON printed by the cell of call id from its tool
// result in r.
func decodeCell(t *testing.T, r provider.Request, id string, v any) {
	t.Helper()
	for _, m := range r.Messages {
		if m.Role != "tool" || m.ToolCallID != id {
			continue
		}
		var result struct {
			Stdout string `json:"stdout"`
		}
		if err := json.Unmarshal([]byte(m.Text), &result); err != nil {
			t.Fatalf("cell %s result %s: %v", id, m.Text, err)
		}
		if err := json.Unmarshal([]byte(result.Stdout), v); err != nil {
			t.Fatalf("cell %s stdout %q: %v", id, result.Stdout, err)
		}
		return
	}
	t.Fatalf("no result for cell %s", id)
}
