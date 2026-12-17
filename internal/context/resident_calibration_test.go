package context

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func TestResidentSystemEditKeepsHistoryCostNotCache(t *testing.T) {
	ctx := t.Context()
	db, id, ids := residentStore(t, 30)
	cfg := residentConfig()
	cfg.Model = "fixture/model"
	cfg.ContextTokens = 40000
	settings := residentSettings()
	settings.BudgetTokens = 35000
	mem := &fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "Memory A"}}
	build := func() Assembly {
		t.Helper()
		m, err := New(mem, db, nil, cfg)
		if err != nil {
			t.Fatal(err)
		}
		a, err := m.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	cold := build()
	const prompt = 18000
	if err := cold.RecordResidentUsage(id, cfg.Model, prompt); err != nil {
		t.Fatal(err)
	}
	if err := db.PutStates(ctx, cold.Accept); err != nil {
		t.Fatal(err)
	}
	// The cold estimate no longer fits. A fresh manager must still fit the
	// measured history after a same-size edit, without preparing new folds.
	cfg.ContextTokens = 22000
	settings.BudgetTokens = 21000
	if b := build().Manifest.Budget; b.Level() != prompt || b.InputLimit >= cold.Manifest.Budget.Level() {
		t.Fatalf("bad control: %+v", b)
	}
	mem.snapshot = memory.Snapshot{Revision: "b", Text: "Memory B"}
	edited := build()
	b := edited.Manifest.Budget
	if b.EstimateBasis != "usage" || b.Level() <= prompt || b.Level() > prompt+systemBlock || !slices.Equal(ids, edited.Manifest.HistoryIDs) {
		t.Fatalf("edit: %+v", b)
	}
	m, err := New(mem, db, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	choice, err := m.choice(ctx, id, edited.System, cfg, settings, projection{Manifest: cold.Manifest, Measure: cold.measure})
	if err != nil || choice.input.Cache != nil || choice.input.Prior == nil {
		t.Fatalf("unexpected cache or lost cut: %v", err)
	}
	if _, err = m.BuildOverflowStep(ctx, id, "base", settings, edited.Manifest.Resolution.Tokens); !errors.Is(err, ErrBudget) {
		t.Fatalf("rejected size reused: %v", err)
	}
	mem.snapshot.Text = strings.Repeat("z", 18000)
	if _, err = m.BuildStep(ctx, id, "base", settings); !errors.Is(err, ErrBudget) {
		t.Fatalf("system growth bypassed hard limit: %v", err)
	}
	// Neither failed build nor the discarded edit replaces the old receipt.
	mem.snapshot = memory.Snapshot{Revision: "a", Text: "Memory A"}
	if got := build().Manifest.Budget.Level(); got != prompt {
		t.Fatalf("lost anchor: %d", got)
	}
	// The reserve belongs to one draft; it must not compound across edits.
	for _, text := range []string{"Memory B", "Memory C", "Memory D"} {
		mem.snapshot = memory.Snapshot{Revision: text, Text: text}
		a := build()
		if a.Manifest.Budget.Level() != b.Level() || a.Manifest.Resolution.Tokens != edited.Manifest.Resolution.Tokens {
			t.Fatal("compounded edit reserve")
		}
		if err = a.RecordResidentUsage(id, cfg.Model, prompt); err != nil {
			t.Fatal(err)
		}
		if err = db.PutStates(ctx, a.Accept); err != nil {
			t.Fatal(err)
		}
	}
	if err = m.SetNotes(ctx, id, "new notes"); err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, id, store.Message{Role: "assistant", Text: strings.Repeat("a", 3000)}); err != nil {
		t.Fatal(err)
	}
	if got := build().Manifest.Budget.Level(); got <= prompt+1000 || got >= prompt+2200 {
		t.Fatalf("notes and tail: %d", got)
	}
}

func TestResidentCalibrationCompatibility(t *testing.T) {
	ctx := t.Context()
	db, id, _ := residentStore(t, 3)
	cfg := residentConfig()
	cfg.Model = "fixture/model"
	cfg.Thinking = "medium"
	cfg.ToolDescription = "tool"
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "a", Text: "memory"}}, db, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	settings := residentSettings()
	a, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	const extra = 900
	if err = a.RecordResidentUsage(id, cfg.Model, a.Manifest.Budget.Level()+extra); err != nil {
		t.Fatal(err)
	}
	check := func(config Config, system string, anchor, cache bool) {
		t.Helper()
		c, err := m.choice(ctx, id, system, config, settings, projection{Manifest: a.Manifest, Measure: a.measure})
		if err != nil {
			t.Fatal(err)
		}
		if (c.prompt > 0) != anchor || (c.input.Cache != nil) != cache || c.input.Prior == nil {
			t.Fatalf("prompt=%d cache=%v", c.prompt, c.input.Cache != nil)
		}
		if anchor && c.input.Budget.FixedTokens < textTokens(len(system))+extra {
			t.Fatal("lost fixed overhead")
		}
	}
	check(cfg, a.System, true, true)
	check(cfg, "new"+a.System, true, false)
	other := cfg
	other.Model = "fixture/other"
	check(other, a.System, false, false)
	other = cfg
	other.Thinking = "high"
	check(other, a.System, false, false)
	other = cfg
	other.ToolDescription = "different"
	check(other, a.System, false, false)
	a.measure = nil
	check(cfg, a.System, true, true)
	check(cfg, "new"+a.System, false, false)
}

func TestResidentSystemMeasureBoundedAndPrivate(t *testing.T) {
	for _, n := range []int{1, 2, 512, 1025, 1026, 1 << 20} {
		text := strings.Repeat("x", n)
		m := measureSystem(Config{}, text)
		if len(m.Blocks) > 8192 || n >= systemBlock && m.changedBytes(text) != 0 {
			t.Fatalf("invalid block coverage for %d bytes", n)
		}
		for i := range m.count() {
			if m.length(i) < systemBlock {
				t.Fatal("fingerprinted a short fragment")
			}
		}
	}
	db, id, _ := residentStore(t, 1)
	m := residentManager(t, db, nil)
	a, err := m.BuildStep(t.Context(), id, "base", residentSettings())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(a.Manifest)
	if err != nil || bytes.Contains(data, []byte(`"blocks"`)) || !bytes.Contains(a.Accept["context:projection:"+id], []byte(`"blocks"`)) {
		t.Fatal("fingerprints must be private to the projection")
	}
}
