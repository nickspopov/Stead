package memory

import (
	"context"
	"time"
)

type pushLoopConfig struct {
	initialRetry time.Duration
	maxRetry     time.Duration
	rescan       time.Duration
}

var defaultPushLoopConfig = pushLoopConfig{
	initialRetry: 5 * time.Second,
	maxRetry:     5 * time.Minute,
	rescan:       5 * time.Minute,
}

func (m *Memory) signalPush() {
	if m.pushSignals == nil {
		return
	}
	select {
	case m.pushSignals <- struct{}{}:
	default:
	}
}

// RunPushLoop reconciles committed main revisions by calling sync until ctx is
// cancelled. Callers run at most one loop per Memory handle; sync runs without
// holding the memory write lock.
func (m *Memory) RunPushLoop(ctx context.Context, sync func(context.Context, string) error) {
	m.runPushLoop(ctx, sync, defaultPushLoopConfig)
}

func (m *Memory) runPushLoop(ctx context.Context, sync func(context.Context, string) error, cfg pushLoopConfig) {
	if sync == nil || ctx.Err() != nil {
		return
	}
	var rescanCh <-chan time.Time
	if cfg.rescan > 0 {
		ticker := time.NewTicker(cfg.rescan)
		defer ticker.Stop()
		rescanCh = ticker.C
	}

	var syncedSHA string
	var retryDelay time.Duration

	for {
		if ctx.Err() != nil {
			return
		}
		// Drain any signal already queued before reading Revision so commits
		// published after Revision remain signaled for the next pass.
		select {
		case <-m.pushSignals:
		default:
		}

		err := m.reconcileOnce(ctx, sync, &syncedSHA)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			retryDelay = nextRetryDelay(retryDelay, cfg.initialRetry, cfg.maxRetry)
			timer := time.NewTimer(retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}

		retryDelay = 0
		select {
		case <-ctx.Done():
			return
		case <-m.pushSignals:
		case <-rescanCh:
		}
	}
}

func (m *Memory) reconcileOnce(ctx context.Context, sync func(context.Context, string) error, syncedSHA *string) error {
	rev, err := m.Revision(ctx)
	if err != nil {
		return err
	}
	if rev == "" || rev == *syncedSHA {
		return nil
	}
	if err := sync(ctx, rev); err != nil {
		return err
	}
	*syncedSHA = rev
	return nil
}

func nextRetryDelay(current, initial, max time.Duration) time.Duration {
	if initial <= 0 {
		return 0
	}
	if current <= 0 {
		if max > 0 && initial > max {
			return max
		}
		return initial
	}
	next := current * 2
	if next <= 0 || (max > 0 && next > max) {
		return max
	}
	return next
}
