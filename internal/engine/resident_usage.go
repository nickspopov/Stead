package engine

import (
	"context"
	"errors"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

// Counts provider Complete calls, not wire attempts or accepted folds.
// Fold calls have no conversational model event: their input must never
// anchor the next turn's context estimate. The conversation gate serializes
// these counters with both inline folds and background preparation.
type foldUsage struct {
	Calls        int64          `json:"calls"`
	Cancelled    int64          `json:"cancelled"`
	Errors       int64          `json:"errors"`
	UnknownUsage int64          `json:"unknownUsage"`
	DurationNS   int64          `json:"durationNS"`
	Tokens       provider.Usage `json:"tokens"`
}

func (e *Engine) recordFoldUsage(ctx context.Context, id, model string, background bool, elapsed time.Duration, usage *provider.Usage, callErr error) error {
	phase := "inline"
	if background {
		phase = "background"
	}
	key := "resident/fold-usage/" + id + "/" + phase + "/" + model
	var total foldUsage
	if err := e.readContinual(ctx, key, &total); err != nil {
		return err
	}
	total.Calls++
	total.DurationNS += elapsed.Nanoseconds()
	if errors.Is(callErr, context.Canceled) {
		total.Cancelled++
	} else if callErr != nil {
		total.Errors++
	}
	if usage == nil {
		total.UnknownUsage++
	} else {
		total.Tokens.Input += usage.Input
		total.Tokens.Output += usage.Output
		total.Tokens.TotalTokens += usage.TotalTokens
		total.Tokens.CacheRead += usage.CacheRead
		total.Tokens.CacheWrite += usage.CacheWrite
	}
	return e.writeContinual(ctx, key, total)
}
