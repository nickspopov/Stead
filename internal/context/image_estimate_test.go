package context

import (
	"testing"

	"github.com/nickspopov/stead/internal/hostfiles"
)

func TestImageEstimate(t *testing.T) {
	const opus, opus56, astra = "anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6", "openai-codex/gpt-6.3-astra"
	side := hostfiles.MaxImageSide
	cases := []struct {
		model         string
		width, height int
		want          int
	}{
		{opus, 1, 1, 1 + imageFramingTokens},
		{opus, 750, 1, 1 + imageFramingTokens},
		{opus, 751, 1, 2 + imageFramingTokens},
		{astra, 315, 256, 108 + imageFramingTokens},
		{astra, 443, 360, 213 + imageFramingTokens},
		{opus, 1568, 1061, 2219 + imageFramingTokens},
		{opus56, 1568, 1061, 2219 + imageFramingTokens},
		{opus, side, side, 3279 + imageFramingTokens},
		{opus, 100000, 100000, 3279 + imageFramingTokens},
		{opus, 0, 10, 4096},
		{opus, 10, -1, 4096},
		{"anthropic/claude-sonnet-5-5", 10, 10, 4096},
		{"openai-codex/gpt-6.2-astra", 10, 10, 4096},
		{"", 10, 10, 4096},
	}
	for _, c := range cases {
		if got := imageEstimate(c.model, c.width, c.height, 4096); got != c.want {
			t.Errorf("imageEstimate(%q, %d, %d) = %d, want %d", c.model, c.width, c.height, got, c.want)
		}
	}
}

func TestImageEstimateMonotonic(t *testing.T) {
	for _, model := range []string{"anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6", "openai-codex/gpt-6.3-astra"} {
		for w := 1; w <= 2100; w += 37 {
			for h := 1; h <= 2100; h += 41 {
				e := imageEstimate(model, w, h, 0)
				if imageEstimate(model, w+37, h, 0) < e || imageEstimate(model, w, h+41, 0) < e || imageEstimate(model, h, w, 0) != e {
					t.Fatalf("%s: not monotonic or symmetric at %dx%d", model, w, h)
				}
			}
		}
	}
}
