package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

const (
	prewarmHit       = "hit"
	prewarmMiss      = "miss"
	prewarmError     = "error"
	prewarmCancelled = "cancelled"
	// prewarmUnknown marks a reserved attempt without a recorded outcome: in
	// flight, or lost to a crash.
	prewarmUnknown = "unknown"
)

var (
	errPrewarmDisabled = errors.New("prewarm is disabled: daily limit is zero")
	errPrewarmLimit    = errors.New("prewarm daily limit reached")
	errPrewarmClock    = errors.New("prewarm refused: clock is before the last attempt")
	errPrewarmStale    = errors.New("prewarm reservation is not the latest open attempt")
)

// PrewarmUsage counts one UTC day of prewarm attempts. A reservation counts
// as UnknownUsage until finished with reported usage, so an attempt lost to a
// crash stays unknown. Misses have no counter of their own.
type PrewarmUsage struct {
	Day          string     `json:"day"`
	Attempts     int64      `json:"attempts"`
	Hits         int64      `json:"hits"`
	Errors       int64      `json:"errors"`
	Cancelled    int64      `json:"cancelled"`
	UnknownUsage int64      `json:"unknown_usage"`
	Input        int64      `json:"input"`
	CacheRead    int64      `json:"cache_read"`
	CacheWrite   int64      `json:"cache_write"`
	Output       int64      `json:"output"`
	LastAt       *time.Time `json:"last_at"`
	LastOutcome  string     `json:"last_outcome"`
}

func prewarmUsageKey(id string) string { return "resident/prewarm-usage/" + id }

func prewarmDay(now time.Time) string { return now.UTC().Format(time.DateOnly) }

// prewarmUsage returns today's counts; a stored earlier day reads as zero.
func (e *Engine) prewarmUsage(ctx context.Context, id string, now time.Time) (PrewarmUsage, error) {
	var stored PrewarmUsage
	if err := e.readContinual(ctx, prewarmUsageKey(id), &stored); err != nil {
		return PrewarmUsage{}, err
	}
	if day := prewarmDay(now); stored.Day != day {
		return PrewarmUsage{Day: day}, nil
	}
	return stored, nil
}

// reservePrewarm persists one attempt before the provider call. Over the cap
// it returns today's counts with errPrewarmLimit.
func (e *Engine) reservePrewarm(ctx context.Context, id string, now time.Time, limit int) (PrewarmUsage, error) {
	if limit <= 0 {
		return PrewarmUsage{}, errPrewarmDisabled
	}
	var stored PrewarmUsage
	if err := e.readContinual(ctx, prewarmUsageKey(id), &stored); err != nil {
		return PrewarmUsage{}, err
	}
	now = now.UTC()
	if stored.LastAt != nil && now.Before(*stored.LastAt) {
		return PrewarmUsage{}, fmt.Errorf("%w (%s)", errPrewarmClock, stored.LastAt.Format(time.RFC3339Nano))
	}
	usage := stored
	if day := prewarmDay(now); usage.Day != day {
		usage = PrewarmUsage{Day: day}
	}
	if usage.Attempts >= int64(limit) {
		return usage, errPrewarmLimit
	}
	usage.Attempts++
	usage.UnknownUsage++
	usage.LastAt, usage.LastOutcome = &now, prewarmUnknown
	if err := e.writeContinual(ctx, prewarmUsageKey(id), usage); err != nil {
		return PrewarmUsage{}, err
	}
	return usage, nil
}

// finishPrewarm records the outcome of the reservation; usage nil keeps the
// attempt unknown. The attempt stays on its reserved day across midnight.
func (e *Engine) finishPrewarm(ctx context.Context, id string, reserved PrewarmUsage, outcome string, usage *provider.Usage) error {
	var stored PrewarmUsage
	if err := e.readContinual(ctx, prewarmUsageKey(id), &stored); err != nil {
		return err
	}
	if stored.LastOutcome != prewarmUnknown || stored.Day != reserved.Day || stored.Attempts != reserved.Attempts ||
		stored.LastAt == nil || reserved.LastAt == nil || !stored.LastAt.Equal(*reserved.LastAt) {
		return errPrewarmStale
	}
	switch outcome {
	case prewarmHit:
		stored.Hits++
	case prewarmMiss:
	case prewarmError:
		stored.Errors++
	case prewarmCancelled:
		stored.Cancelled++
	default:
		return fmt.Errorf("unknown prewarm outcome %q", outcome)
	}
	if usage != nil {
		stored.UnknownUsage--
		stored.Input += usage.Input
		stored.CacheRead += usage.CacheRead
		stored.CacheWrite += usage.CacheWrite
		stored.Output += usage.Output
	}
	stored.LastOutcome = outcome
	return e.writeContinual(ctx, prewarmUsageKey(id), stored)
}
