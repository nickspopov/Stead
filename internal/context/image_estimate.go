package context

import "github.com/nickspopov/stead/internal/hostfiles"

// imageFramingTokens allows for the block envelope around one image.
const imageFramingTokens = 16

// imageEstimate returns the input tokens one image of width x height pixels
// is estimated to use on supported models, else unknown. Each side is first
// capped at hostfiles.MaxImageSide, which bounds the fitted image from above and
// keeps the estimate non-decreasing in either side. The known families are
// estimated as ceil(area/750) plus framing; observed medians lie below that rate.
func imageEstimate(model string, width, height, unknown int) int {
	switch model {
	case "anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6", "openai-codex/gpt-6.3-astra":
	default:
		return unknown
	}
	if width <= 0 || height <= 0 {
		return unknown
	}
	width, height = min(width, hostfiles.MaxImageSide), min(height, hostfiles.MaxImageSide)
	return (width*height+749)/750 + imageFramingTokens
}
