package context

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// A prefix-only projection may be much coarser than any cut a fresh build
// would select. Cold selection must not inherit its hysteresis or write a
// migration receipt until the model step itself commits.
func TestResidentReconsidersLegacyProjectionOnlyOnAccept(t *testing.T) {
	ctx := t.Context()
	s, id, ids := residentStore(t, 12)
	rows, err := s.TimedMessagesFrom(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := groups(rows)
	if err != nil {
		t.Fatal(err)
	}
	add := func(level int, from, through int64) store.SummaryRecord {
		f, err := s.AddFold(ctx, store.SummaryRecord{ConversationID: id, Level: level, FromID: from, ThroughID: through, CreatedNS: 1, Model: "fixture/model", Text: "I recorded the old decision."}, 1)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	var children []store.SummaryRecord
	for i := 0; i < 20; i += 2 {
		children = append(children, add(1, rows[parts[i].start].ID, rows[parts[i+1].end-1].ID))
	}
	old := add(2, ids[0], children[len(children)-1].ThroughID)
	key := "context:projection:" + id
	raw := ids[slices.Index(ids, old.ThroughID)+1:]
	legacy, _ := json.Marshal(projection{Manifest: Manifest{BuiltNS: 1, Folds: []int64{old.ID}, SummaryThrough: old.ThroughID, HistoryIDs: raw}})
	if err = s.PutState(ctx, key, legacy); err != nil {
		t.Fatal(err)
	}
	settings := residentSettings()
	settings.BudgetTokens = 7400
	noCall := func(context.Context, string) (string, error) {
		t.Fatal("reconsidering a prepared tree called the model")
		return "", nil
	}
	build := func() Assembly {
		t.Helper()
		a, err := residentManager(t, s, noCall).BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatal(err)
		}
		checkLayout(t, s, a.Manifest, ids)
		return a
	}
	a, b := build(), build()
	if a.Manifest.LayoutPolicy != residentLayoutPolicy || a.Manifest.Resolution.Sequence != 1 || !reflect.DeepEqual(a.History, b.History) || a.System != b.System || len(a.Manifest.Folds) == 0 || slices.Contains(a.Manifest.Folds, old.ID) || len(a.Manifest.HistoryIDs) <= len(raw) || a.Manifest.HistoryIDs[0] != ids[0] {
		t.Fatalf("unexpected rebuild: %+v", a.Manifest)
	}
	if !strings.Contains(a.System, "never renews") || strings.Contains(a.System, old.Text) {
		t.Fatal("historical permissions not isolated")
	}
	if got, err := s.GetState(ctx, key); err != nil || string(got) != string(legacy) {
		t.Fatalf("discarded build changed receipt: %v", err)
	}
	if err = s.PutStates(ctx, b.Accept); err != nil {
		t.Fatal(err)
	}
	again := build()
	if again.Manifest.Resolution.Sequence != 2 || !reflect.DeepEqual(b.History, again.History) {
		t.Fatal("restart discarded the accepted cut")
	}
	// A policy-only change uses the same receipt format. Validate the
	// previous cut as usual, then drop its inertia exactly once.
	m := residentManager(t, s, noCall)
	c, err := m.choice(ctx, id, b.System, residentConfig(), settings, projection{Manifest: b.Manifest, Measure: b.measure})
	if err != nil {
		t.Fatal(err)
	}
	c.input.Prior = nil
	c.input.Cache = nil
	next := residentLayoutPolicy + 1
	if err = c.previous(b.Manifest, next); err != nil || c.input.Prior != nil || c.input.Cache != nil {
		t.Fatalf("retained compressed cut across policy change: %v", err)
	}
	newer := b.Manifest
	newer.LayoutPolicy = next
	if err = c.previous(newer, next); err != nil || c.input.Prior == nil {
		t.Fatalf("repeated policy change: %v", err)
	}
	data, _ := json.Marshal(projection{Manifest: newer})
	if err = s.PutState(ctx, key, data); err != nil {
		t.Fatal(err)
	}
	if _, err = m.BuildStep(ctx, id, "base", settings); err == nil || !strings.Contains(err.Error(), "unsupported Resident layout policy") {
		t.Fatalf("downgrade: %v", err)
	}
	if n, err := m.Prepare(ctx, id, settings, 1, 1); n != 0 || err == nil {
		t.Fatalf("downgrade prepared %d, %v", n, err)
	}
	if got, err := s.GetState(ctx, key); err != nil || string(got) != string(data) {
		t.Fatal("downgrade changed accepted state")
	}
	if original, err := s.Summary(ctx, old.ID); err != nil || original != old {
		t.Fatalf("old fold changed: %v", err)
	}
	if after, err := s.TimedMessagesFrom(ctx, id, 0); err != nil || !reflect.DeepEqual(rows, after) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestResidentRawCutSurvivesPolicyChange(t *testing.T) {
	s, id, _ := residentStore(t, 2)
	m := residentManager(t, s, nil)
	ctx := t.Context()
	settings := residentSettings()
	a, err := m.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{0, residentLayoutPolicy} {
		old := a.Manifest
		old.LayoutPolicy = version
		if version == 0 {
			old.Resolution = nil
		}
		c, err := m.choice(ctx, id, a.System, residentConfig(), settings, projection{Manifest: old})
		if err != nil {
			t.Fatal(err)
		}
		if err = c.previous(old, residentLayoutPolicy+1); err != nil || c.input.Prior == nil || len(c.input.Prior.Leaves) != len(old.HistoryIDs) {
			t.Fatalf("discarded raw cut: %v", err)
		}
	}
}
