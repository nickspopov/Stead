package context

import "testing"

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
