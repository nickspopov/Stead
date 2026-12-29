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
	if n, err := m.Prepare(ctx, id, settings, 1, 100); err != nil || n != 0 {
		t.Fatalf("held-back segment wrote %d records: %v", n, err)
	}
	grow(200000)
	history = rows()
	calls, err := m.Prepare(ctx, id, settings, 1, 100)
	if err != nil || calls != 2 {
		t.Fatalf("~200k: prepared %d records (%v)", calls, err)
	}
	index, err := m.sourceIndex(ctx, id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := index.windows(settings, Manifest{})
	first, err := db.FoldAt(ctx, id, 1, history[head].ID)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := groups(history)
	if err != nil {
		t.Fatal(err)
	}
	end := 0
	for _, g := range parts {

		if history[g.end-1].ID == first.ThroughID && g.complete {
			end = g.end
		}
	}
	if end == 0 {
		t.Fatalf("the segment ends inside a group at [m%d]", first.ThroughID)
	}
	if segment, full, err := segmentEnd(history[head:], settings.SegmentTokens); err != nil || !full || head+segment != end {
		t.Fatalf("wrong first segment end %d, want %d: %v", end, head+segment, err)
	}
	opening, err := db.FoldAt(ctx, id, 1, history[0].ID)
	if err != nil || opening.ThroughID != history[head-1].ID {
		t.Fatalf("opening not covered exactly: %+v %v", opening, err)
	}
	if after := weigh(history[end:]); after < settings.TailTokens {
		t.Fatalf("preparation left %d tokens after the segment", after)
	}

	// The step at the provider's report grows by tokens, not projected bytes.
	if err = built.RecordResidentUsage(id, "p/m", 150000); err != nil {
		t.Fatal(err)
	}
	if err = db.PutStates(ctx, built.Accept); err != nil {
		t.Fatal(err)
	}
	s.usage = store.ModelUsage{Model: "p/m", PromptTokens: 99000, StartedNS: built.Manifest.BuiltNS + 1}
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
	overflow, err := m.BuildOverflowStep(ctx, id, "base", settings, anchored.Manifest.Budget.Level())
	if err != nil {
		t.Fatal(err)
	}
	if len(overflow.Manifest.Folds) == 0 || overflow.Manifest.HistoryIDs[0] != history[0].ID {
		t.Fatal("overflow lost head or folded nothing")
	}
	end, err = foldable(history, settings.TailTokens, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for attempts := 0; ; attempts++ {
		if attempts > 10 {
			t.Fatal("overflow never exhausted")
		}
		ids := overflow.Manifest.HistoryIDs
		for i, msg := range history[end:] {
			if ids[len(ids)-(len(history)-end)+i] != msg.ID {
				t.Fatal("overflow removed protected tail")
			}
		}
		if err = db.PutStates(ctx, overflow.Accept); err != nil {
			t.Fatal(err)
		}
		next, err := m.BuildOverflowStep(ctx, id, "base", settings, overflow.Manifest.Budget.Level())
		if errors.Is(err, ErrBudget) {
			break
		}
		if err != nil || next.Manifest.Budget.Level() >= overflow.Manifest.Budget.Level() {
			t.Fatalf("overflow failed to shrink: %v", err)
		}
		overflow = next
	}
	if data, _ := db.GetState(ctx, "context:projection:"+id); !reflect.DeepEqual(json.RawMessage(data), overflow.Accept["context:projection:"+id]) {
		t.Fatal("a failed overflow changed the accepted projection")
	}
}
