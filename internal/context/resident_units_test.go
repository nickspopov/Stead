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

// usageStore reports a fixed provider usage.
type usageStore struct {
	*store.Store
	usage store.ModelUsage
}

func (s *usageStore) LatestModelUsage(context.Context, string) (store.ModelUsage, error) {
	return s.usage, nil
}

// appendPacket appends one realistic owner packet: a request, an assistant
// turn with a tool call and its result, and a closing answer. The assistant
// rows carry native provider metadata far larger than their text.
func appendPacket(t *testing.T, s *store.Store, id string, n int) {
	t.Helper()
	native := json.RawMessage(`{"native":"` + strings.Repeat("x", 12000) + `"}`)
	call := fmt.Sprintf("call-%d", n)
	if _, err := s.AppendBatch(context.Background(), id, []store.Message{
		{Role: "user", Text: fmt.Sprintf("request %d ", n) + strings.Repeat("q", 600), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: "Checking. " + strings.Repeat("n", 900), ProviderData: native},
		{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"` + strings.Repeat("c", 900) + `"}`, ProviderData: native},
		{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: "exit 0 " + strings.Repeat("r", 6000)},
		{Role: "assistant", Text: "Done. " + strings.Repeat("d", 600), ProviderData: native},
	}); err != nil {
		t.Fatal(err)
	}
}

// The Resident's tail and segment are estimated tokens of what messages say,
// not projected JSON: with large native metadata, ~112k tokens of history
// prepares nothing, past 132k the first whole 32k segment is prepared and the
// newest 100k stay verbatim; usage growth counts in tokens; an overflow never
// folds the protected tail and fails closed once only the tail is left.
func TestResidentUnitsOnRealisticSnapshot(t *testing.T) {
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
	s := &usageStore{Store: db}
	cfg := Config{Model: "p/m", PromptVersion: "test-v1", ProviderData: func(raw json.RawMessage) (json.RawMessage, error) { return raw, nil }}
	f := &fakeFolds{}
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, s, f.summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.ResidentSettings{BudgetTokens: 400000, TailTokens: 100000, SegmentTokens: 32000, FoldTokens: 2000}
	cfg, _ = normalizeConfig(cfg)
	weigh := func(rows []store.Message) int {
		t.Helper()
		n, err := residentTokens(rows, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	rows := func() []store.Message {
		t.Helper()
		rows, err := db.TimedMessagesFrom(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	packets := 0
	grow := func(tokens int) {
		for weigh(rows()) < tokens {
			appendPacket(t, db, id, packets)
			packets++
		}
	}

	grow(110000)
	history := rows()
	if size := weigh(history); size > 113000 {
		t.Fatalf("fixture has %d tokens", size)
	}
	if bytes, _ := historyTokens(history, cfg); bytes/3 < 3*(settings.TailTokens+settings.SegmentTokens) {
		t.Fatalf("native metadata too small to matter: %d projected bytes", bytes)
	}
	if calls, err := m.Prepare(ctx, id, settings, 1, 100); err != nil || calls != 0 {
		t.Fatalf("~112k: prepared %d records (%v)", calls, err)
	}
	built, err := m.BuildStep(ctx, id, "base", settings)
	if b := built.Manifest.Budget; err != nil || len(built.Manifest.Folds) != 0 || b.EstimateBasis != "bytes" || b.Level() < 110000 || b.Level() > 115000 {
		t.Fatalf("~112k build: folds %v budget %+v (%v)", built.Manifest.Folds, built.Manifest.Budget, err)
	}

	grow(140000)
	history = rows()
	calls, err := m.Prepare(ctx, id, settings, 1, 100)
	if err != nil || calls != 1 {
		t.Fatalf("~140k: prepared %d records (%v)", calls, err)
	}
	first, err := db.FoldAt(ctx, id, 1, history[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := groups(history)
	if err != nil {
		t.Fatal(err)
	}
	end, largest := 0, 0
	for _, g := range parts {
		largest = max(largest, weigh(history[g.start:g.end]))
		if history[g.end-1].ID == first.ThroughID && g.complete {
			end = g.end
		}
	}
	if end == 0 {
		t.Fatalf("the segment ends inside a group at [m%d]", first.ThroughID)
	}
	if size := weigh(history[:end]); size > settings.SegmentTokens || size <= settings.SegmentTokens-largest {
		t.Fatalf("first segment has %d tokens, groups up to %d", size, largest)
	}
	if after := weigh(history[end:]); after < settings.TailTokens {
		t.Fatalf("preparation left %d tokens after the segment", after)
	}

	// The step at the provider's report grows by tokens, not projected bytes.
	if err = db.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	s.usage = store.ModelUsage{Model: "p/m", PromptTokens: 150000, StartedNS: built.Manifest.BuiltNS + 1}
	anchored, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	b, last := anchored.Manifest.Budget, built.Manifest.Budget
	added := weigh(history[len(built.Manifest.HistoryIDs):])
	if growth := b.EstimatedInputTokens - 150000; b.EstimateBasis != "usage" || growth < added || growth > added+added/10 {
		t.Fatalf("usage growth %d for %d added tokens: %+v", growth, added, b)
	}
	if b.ByteInputTokens-last.ByteInputTokens < 2*added {
		t.Fatal("growth was already in tokens")
	}

	// An overflow folds before the tail only, then merges, then fails closed.
	overflow, err := m.BuildOverflowStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	verbatim := history[len(history)-len(overflow.Manifest.HistoryIDs):]
	if len(overflow.Manifest.Folds) == 0 || verbatim[0].ID != overflow.Manifest.HistoryIDs[0] {
		t.Fatalf("overflow folds %v", overflow.Manifest.Folds)
	}
	if size := weigh(verbatim); size > settings.TailTokens || size <= settings.TailTokens-largest {
		t.Fatalf("overflow kept %d verbatim tokens", size)
	}
	for range 10 {
		if err = db.PutStates(ctx, overflow.Accept); err != nil {
			t.Fatal(err)
		}
		next, err := m.BuildOverflowStep(ctx, id, "base", settings)
		if errors.Is(err, ErrBudget) {
			break
		}
		if err != nil || !reflect.DeepEqual(next.Manifest.HistoryIDs, overflow.Manifest.HistoryIDs) || len(next.Manifest.Folds) >= len(overflow.Manifest.Folds) {
			t.Fatalf("overflow changed the tail or merged nothing: %v", err)
		}
		overflow = next
	}
	if len(overflow.Manifest.Folds) != 1 {
		t.Fatalf("overflow stopped at %d folds", len(overflow.Manifest.Folds))
	}
	if data, _ := db.GetState(ctx, "context:projection:"+id); !reflect.DeepEqual(json.RawMessage(data), overflow.Accept["context:projection:"+id]) {
		t.Fatal("a failed overflow changed the accepted projection")
	}
}
