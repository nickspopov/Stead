package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func prewarmTestEngine(t *testing.T, path string) *Engine {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Engine{Store: db}
}

func TestPrewarmUsageCountsOutcomesWithinDailyLimit(t *testing.T) {
	ctx := t.Context()
	e := prewarmTestEngine(t, filepath.Join(t.TempDir(), "s.sqlite"))
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.FixedZone("CET", 3600))
	if _, err := e.reservePrewarm(ctx, "c", now, 0); !errors.Is(err, errPrewarmDisabled) {
		t.Fatal(err)
	}
	if u, err := e.prewarmUsage(ctx, "c", now); err != nil || !reflect.DeepEqual(u, PrewarmUsage{Day: "2026-12-15"}) {
		t.Fatal(u, err)
	}
	if raw, err := e.Store.GetState(ctx, prewarmUsageKey("c")); err != nil || raw != nil {
		t.Fatal("read or disabled reservation wrote state", string(raw), err)
	}
	steps := []struct {
		outcome string
		usage   *provider.Usage
	}{
		{prewarmHit, &provider.Usage{Input: 3, CacheRead: 1000, CacheWrite: 7}},
		{prewarmMiss, &provider.Usage{Input: 5, CacheWrite: 900, Output: 1}},
		{prewarmError, nil},
		{prewarmCancelled, nil},
	}
	for i, step := range steps {
		r, err := e.reservePrewarm(ctx, "c", now.Add(time.Duration(i)*time.Minute), len(steps))
		if err != nil || r.Attempts != int64(i+1) || r.LastOutcome != prewarmUnknown {
			t.Fatal(r, err)
		}
		if err := e.finishPrewarm(ctx, "c", r, step.outcome, step.usage); err != nil {
			t.Fatal(err)
		}
		if err := e.finishPrewarm(ctx, "c", r, step.outcome, step.usage); !errors.Is(err, errPrewarmStale) {
			t.Fatal("second finish:", err)
		}
	}
	got, err := e.reservePrewarm(ctx, "c", now.Add(time.Hour), len(steps))
	if !errors.Is(err, errPrewarmLimit) {
		t.Fatal(err)
	}
	last := now.Add(3 * time.Minute).UTC()
	want := PrewarmUsage{Day: "2026-12-15", Attempts: 4, Hits: 1, Errors: 1, Cancelled: 1, UnknownUsage: 2,
		Input: 8, CacheRead: 1000, CacheWrite: 907, Output: 1, LastAt: &last, LastOutcome: prewarmCancelled}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	raw, err := e.Store.GetState(ctx, prewarmUsageKey("c"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range fields {
			if !yield(k) {
				return
			}
		}
	})
	if !slices.Equal(keys, []string{"attempts", "cache_read", "cache_write", "cancelled", "day", "errors", "hits", "input", "last_at", "last_outcome", "output", "unknown_usage"}) {
		t.Fatal(keys)
	}
}

func TestPrewarmUsageRollsOverAtUTCMidnightAndRefusesBackwardsClock(t *testing.T) {
	ctx := t.Context()
	e := prewarmTestEngine(t, filepath.Join(t.TempDir(), "s.sqlite"))
	late := time.Date(2026, 12, 15, 23, 59, 59, 0, time.UTC)
	r, err := e.reservePrewarm(ctx, "c", late, 1)
	if err != nil {
		t.Fatal(err)
	}
	next := late.Add(2 * time.Second)
	if u, err := e.prewarmUsage(ctx, "c", next); err != nil || !reflect.DeepEqual(u, PrewarmUsage{Day: "2026-12-16"}) {
		t.Fatal(u, err)
	}
	if err := e.finishPrewarm(ctx, "c", r, prewarmHit, &provider.Usage{CacheRead: 10}); err != nil {
		t.Fatal(err)
	}
	if u, err := e.prewarmUsage(ctx, "c", late); err != nil || u.Hits != 1 || u.CacheRead != 10 || u.UnknownUsage != 0 {
		t.Fatal(u, err)
	}
	if _, err := e.reservePrewarm(ctx, "c", late.Add(-time.Second), 5); !errors.Is(err, errPrewarmClock) {
		t.Fatal(err)
	}
	u, err := e.reservePrewarm(ctx, "c", next, 1)
	if err != nil || u.Day != "2026-12-16" || u.Attempts != 1 || u.Hits != 0 {
		t.Fatal(u, err)
	}
}

func TestPrewarmAttemptLostToRestartStaysUnknown(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "s.sqlite")
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	before := prewarmTestEngine(t, path)
	lost, err := before.reservePrewarm(ctx, "c", now, 2)
	if err != nil {
		t.Fatal(err)
	}
	before.Store.Close()

	e := prewarmTestEngine(t, path)
	if u, err := e.prewarmUsage(ctx, "c", now); err != nil || u.Attempts != 1 || u.UnknownUsage != 1 || u.LastOutcome != prewarmUnknown {
		t.Fatal(u, err)
	}
	r, err := e.reservePrewarm(ctx, "c", now.Add(time.Minute), 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.finishPrewarm(ctx, "c", lost, prewarmHit, &provider.Usage{CacheRead: 1}); !errors.Is(err, errPrewarmStale) {
		t.Fatal(err)
	}
	if err := e.finishPrewarm(ctx, "c", r, "partial", nil); err == nil || errors.Is(err, errPrewarmStale) {
		t.Fatal(err)
	}
	if err := e.finishPrewarm(ctx, "c", r, prewarmMiss, &provider.Usage{Input: 4}); err != nil {
		t.Fatal(err)
	}
	u, err := e.prewarmUsage(ctx, "c", now)
	if err != nil || u.Attempts != 2 || u.UnknownUsage != 1 || u.Hits != 0 || u.Input != 4 || u.LastOutcome != prewarmMiss {
		t.Fatal(u, err)
	}
	if _, err := e.reservePrewarm(ctx, "c", now.Add(2*time.Minute), 2); !errors.Is(err, errPrewarmLimit) {
		t.Fatal(err)
	}
}
