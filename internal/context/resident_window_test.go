package context

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func windowManager(t *testing.T, state State, tokens int, summarize SummarizeFunc) *Manager {
	t.Helper()
	cfg := residentConfig()
	cfg.ContextTokens = tokens
	m, err := New(&fixedMemory{snapshot: memory.Snapshot{Revision: "rev-A", Text: "root memory"}}, state, summarize, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// On a window below the budget, a layout that fits stays exactly as the larger
// window built it, raw or folded, although its recent window is now bounded.
func TestSmallerWindowKeepsALayoutThatFits(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		exchanges int
		folded    bool
		settings  store.ResidentSettings
	}{
		"raw":    {40, false, store.ResidentSettings{BudgetTokens: 100000, TailTokens: 90000, SegmentTokens: 1400, FoldTokens: 500}},
		"folded": {70, true, store.ResidentSettings{BudgetTokens: 41000, TailTokens: 30000, SegmentTokens: 1400, FoldTokens: 500}},
	} {
		t.Run(name, func(t *testing.T) {
			s, id, _ := residentStore(t, c.exchanges)
			wide, err := windowManager(t, s, 200000, func(context.Context, string) (string, error) { return "I answered the owner's requests.", nil }).BuildStep(ctx, id, "base", c.settings)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.PutStates(ctx, wide.Accept); err != nil {
				t.Fatal(err)
			}
			m := windowManager(t, s, 40000, func(context.Context, string) (string, error) { return "", errors.New("folded a layout that fits") })
			limit, _, _ := thresholds(m.config)
			if fitTail(c.settings, m.config).TailTokens == c.settings.TailTokens || wide.Manifest.Budget.Level() > limit || len(wide.Manifest.Folds) > 0 != c.folded {
				t.Fatalf("the case does not test a bounded window with a fitting layout: limit %d, %+v", limit, wide.Manifest)
			}
			narrow, err := m.BuildStep(ctx, id, "base", c.settings)
			if err != nil {
				t.Fatal(err)
			}
			if narrow.System != wide.System || !reflect.DeepEqual(narrow.History, wide.History) || !reflect.DeepEqual(narrow.Manifest.Folds, wide.Manifest.Folds) || !reflect.DeepEqual(narrow.Manifest.HistoryIDs, wide.Manifest.HistoryIDs) {
				t.Fatalf("layout changed:\n%+v\n%+v", wide.Manifest, narrow.Manifest)
			}
			if narrow.Manifest.BoundedTail {
				t.Fatal("a layout that fits was built with a bounded recent window")
			}
			// Preparation after it does what it does on the larger window.
			if err = s.PutStates(ctx, narrow.Accept); err != nil {
				t.Fatal(err)
			}
			prepared := func(tokens int) int {
				calls, err := windowManager(t, s, tokens, func(context.Context, string) (string, error) { return "", errors.New("stop") }).Prepare(ctx, id, c.settings, 1, 1)
				if err != nil && calls == 0 {
					t.Fatal(err)
				}
				return calls
			}
			if a, b := prepared(200000), prepared(40000); a != b || name == "raw" && b != 0 {
				t.Fatalf("preparation calls: %d on the larger window, %d on the smaller", a, b)
			}
		})
	}
}

// A recent window larger than the model window used to protect everything from folding.
func TestSmallerWindowFoldsARecentWindowThatDoesNotFit(t *testing.T) {
	s, id, ids := residentStore(t, 70)
	m := windowManager(t, s, 40000, func(context.Context, string) (string, error) { return "I answered the owner's requests.", nil })
	built, err := m.BuildStep(context.Background(), id, "base", store.ResidentSettings{BudgetTokens: 100000, TailTokens: 90000, SegmentTokens: 1400, FoldTokens: 500})
	if err != nil {
		t.Fatal(err)
	}
	if limit, _, _ := thresholds(m.config); len(built.Manifest.Folds) == 0 || !built.Manifest.BoundedTail || built.Manifest.Budget.Level() > limit {
		t.Fatalf("%+v", built.Manifest)
	}
	checkLayout(t, s, built.Manifest, ids)
}

func TestFitTailOnlyWhenTheWindowIsSmallerThanTheBudget(t *testing.T) {
	cfg, err := normalizeConfig(Config{ContextTokens: 272000})
	if err != nil {
		t.Fatal(err)
	}
	limit, _, _ := thresholds(cfg)
	for _, c := range []struct{ budget, tail, want int }{
		{limit, limit - 1, limit - 1}, // the budget fits: as set
		{300000, 120000, 120000},      // the defaults on a standard window
		{700000, 600000, limit / 2},
	} {
		settings := residentSettings()
		settings.BudgetTokens, settings.TailTokens = c.budget, c.tail
		if got := fitTail(settings, cfg); got.TailTokens != c.want || got.BudgetTokens != c.budget {
			t.Errorf("budget %d, tail %d: %+v, want tail %d", c.budget, c.tail, got, c.want)
		}
	}
}

// A summarizer failure ends the build: the bounded recent window is for
// layouts that cannot fit, not a second try of the failed call.
func TestSmallerWindowDoesNotRepeatAFailedFold(t *testing.T) {
	s, id, _ := residentStore(t, 70)
	calls := 0
	m := windowManager(t, s, 40000, func(context.Context, string) (string, error) {
		calls++
		return "", &SummaryFailure{Class: "provider", Err: errors.New("overloaded")}
	})
	// The recent window leaves room to fold, so the first attempt reaches the summarizer.
	settings := store.ResidentSettings{BudgetTokens: 100000, TailTokens: 25000, SegmentTokens: 1400, FoldTokens: 500}
	if bounded := fitTail(settings, m.config); bounded.TailTokens >= settings.TailTokens {
		t.Fatal("the case has no bounded recent window to try")
	}
	_, err := m.BuildStep(context.Background(), id, "base", settings)
	var failure *SummaryFailure
	if !errors.As(err, &failure) || calls != 1 {
		t.Fatalf("%d summarizer calls, %v", calls, err)
	}
}
