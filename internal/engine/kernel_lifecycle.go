package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

const (
	// Above the default 16 task workers and one coordination worker, so that
	// turns outside the pool, such as a Slack message, still get a kernel.
	DefaultMaxKernels        = 24
	DefaultKernelIdleTimeout = 30 * time.Minute
	// By default the most recently used kernels stay for a break of the owner.
	// Subagents take none of these places: they are rarely continued, and one
	// batch of them would push out every conversation the owner comes back to.
	RecentKernels           = 8
	RecentKernelIdleTimeout = 4 * time.Hour
)

// ErrKernelBusy is retryable: all kernel slots currently belong to active runs.
// Admission never waits for a slot while holding a conversation's gate.
var ErrKernelBusy = errors.New("kernel capacity reached; all kernels are active, retry when a run finishes")

const (
	kernelStageStart            = "start"
	kernelStageCheckpointRead   = "checkpoint-read"
	kernelStageCheckpointDecode = "checkpoint-decode"
	kernelStageRestore          = "restore"
)

// kernelStartError names the stage where a kernel could not be provided. Only
// the stage reaches the model; the wrapped error stays host-side.
type kernelStartError struct {
	stage string
	err   error
}

func (e *kernelStartError) Error() string { return e.err.Error() }
func (e *kernelStartError) Unwrap() error { return e.err }

// kernelStageCauses are the model-visible causes; they never carry error text.
var kernelStageCauses = map[string]string{
	kernelStageStart:            "the Python worker failed to start",
	kernelStageCheckpointRead:   "the saved data checkpoint could not be read from the store",
	kernelStageCheckpointDecode: "the saved data checkpoint is corrupt and was kept unchanged",
	kernelStageRestore:          "the saved data checkpoint could not be restored and was kept unchanged",
}

// recordKernelUnavailable answers calls that never reached a kernel, so the
// next run does not repair them as interrupted cells with possible effects.
func (e *Engine) recordKernelUnavailable(ctx context.Context, id, run string, calls []provider.ToolCall, cause error) error {
	stage, text := "kernel", "no Python kernel was available"
	var startErr *kernelStartError
	if errors.As(cause, &startErr) {
		stage, text = startErr.stage, kernelStageCauses[startErr.stage]
	} else if errors.Is(cause, ErrKernelBusy) {
		stage, text = "capacity", "all Python kernel slots are busy; retry when a run finishes"
	}
	data, err := json.Marshal(map[string]string{"error": "Python cell was NOT executed: " + text + ". No code ran.", "stage": stage})
	if err != nil {
		return err
	}
	messages := make([]store.Message, len(calls))
	for i, call := range calls {
		messages[i] = store.Message{Role: "tool", Text: string(data), ToolCallID: call.ID, ToolName: call.Name, Source: toolSource, RunID: run}
	}
	ids, err := e.Store.AppendBatch(ctx, id, messages)
	if err != nil {
		return err
	}
	for i, m := range messages {
		e.observeToolResult(id, run, ids[i], m.ToolCallID, m.ToolName, "error", time.Time{})
	}
	return nil
}

// ensureKernel requires the conversation gate. kernelMu serializes admission,
// creation and removal, but is never held while executing a Python cell.
func (e *Engine) ensureKernel(ctx context.Context, id string, s *session, config Config) error {
	e.kernelMu.Lock()
	defer e.kernelMu.Unlock()
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return errors.New("engine is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.kernel != nil {
		return nil
	}
	limit := e.Config.MaxKernels
	if limit <= 0 {
		limit = DefaultMaxKernels
	}
	for e.liveKernelsLocked() >= limit {
		victimID, victim, gated := e.idleKernelLocked(nil, nil)
		if victim == nil {
			return fmt.Errorf("%w (limit %d)", ErrKernelBusy, limit)
		}
		err := e.evictKernelLocked(ctx, victimID, victim, "capacity", gated)
		if gated {
			<-victim.gate
		}
		if err != nil && !errors.Is(err, errPreparationEnded) {
			return err
		}
	}
	worker, err := kernel.StartInDirectory(ctx, config.Python, config.KernelScript, config.WorkingDirectory, kernelEnvironment(config)...)
	if err != nil {
		return &kernelStartError{stage: kernelStageStart, err: err}
	}
	stage := kernelStageCheckpointRead
	saved, err := e.Store.GetState(ctx, "kernel/"+id)
	var restored *kernel.Checkpoint
	if err == nil && len(saved) > 0 {
		stage = kernelStageCheckpointDecode
		restored = &kernel.Checkpoint{}
		err = json.Unmarshal(saved, restored)
		if err == nil {
			stage = kernelStageRestore
			var unbound []string
			unbound, err = worker.Restore(ctx, *restored)
			for _, name := range unbound {
				delete(restored.Bindings, name)
				restored.Omitted = append(restored.Omitted, name)
			}
		}
	}
	if err != nil {
		return errors.Join(&kernelStartError{stage: stage, err: fmt.Errorf("restore kernel %s: %w", id, err)}, worker.Close())
	}
	s.kernel, s.restored = worker, restored
	e.TouchKernel(id)
	return nil
}

// closeKernel requires the conversation gate, including during Engine.Close.
func (e *Engine) closeKernel(s *session) error {
	e.kernelMu.Lock()
	defer e.kernelMu.Unlock()
	if s.kernel == nil {
		return nil
	}
	err := s.kernel.Close()
	s.kernel, s.restored = nil, nil
	return err
}

// TouchKernel must run before releasing the conversation gate. A whole admitted
// run, including provider calls and host callbacks, counts as active, not idle.
func (e *Engine) TouchKernel(id string) {
	s := e.get(id)
	e.mu.Lock()
	s.lastUsed = time.Now()
	e.mu.Unlock()
}

// EvictIdleKernels is a maintenance hook; the host owns its periodic scheduling.
// It skips busy lifecycle work and conversation gates instead of waiting for
// active cells. Persistence failures leave the kernel resident and are returned.
func (e *Engine) EvictIdleKernels(ctx context.Context) (int, error) {
	if !e.kernelMu.TryLock() {
		return 0, nil
	}
	defer e.kernelMu.Unlock()
	now, timeout := time.Now(), e.Config.KernelIdleTimeout
	var recent map[string]bool
	if timeout <= 0 {
		timeout = DefaultKernelIdleTimeout
		var err error
		if recent, err = e.recentKernelsLocked(ctx); err != nil {
			return 0, err
		}
	}
	due := func(id string, s *session) bool {
		if recent[id] {
			return now.Sub(s.lastUsed) >= RecentKernelIdleTimeout
		}
		return now.Sub(s.lastUsed) >= timeout
	}
	skipped := make(map[string]bool)
	count := 0
	var result error
	for {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(result, err)
		}
		id, s, gated := e.idleKernelLocked(due, skipped)
		if s == nil {
			return count, result
		}
		err := e.evictKernelLocked(ctx, id, s, "idle", gated)
		if gated {
			<-s.gate
		}
		switch {
		case errors.Is(err, errPreparationEnded):
			skipped[id] = true
		case err != nil:
			skipped[id] = true
			result = errors.Join(result, err)
		default:
			count++
		}
	}
}

func (e *Engine) liveKernelsLocked() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	count := 0
	for _, s := range e.sessions {
		if s.kernel != nil {
			count++
		}
	}
	return count
}

// recentKernelsLocked returns the most recently used idle kernels that stay for
// RecentKernelIdleTimeout. Caller holds kernelMu.
func (e *Engine) recentKernelsLocked(ctx context.Context) (map[string]bool, error) {
	type idle struct {
		id   string
		used time.Time
	}
	var kernels []idle
	e.mu.Lock()
	for id, s := range e.sessions {
		if s.kernel != nil && (s.prep || len(s.gate) == 0) {
			kernels = append(kernels, idle{id, s.lastUsed})
		}
	}
	e.mu.Unlock()
	slices.SortFunc(kernels, func(a, b idle) int {
		return cmp.Or(b.used.Compare(a.used), cmp.Compare(a.id, b.id))
	})
	recent := make(map[string]bool, RecentKernels)
	for _, k := range kernels {
		if len(recent) == RecentKernels {
			break
		}
		if e.Tasks != nil {
			_, isChild, err := e.Tasks.Parent(ctx, k.id)
			if err != nil {
				return nil, fmt.Errorf("kernel %s: %w", k.id, err)
			}
			if isChild {
				continue
			}
		}
		recent[k.id] = true
	}
	return recent, nil
}

// idleKernelLocked returns the least-recently-used eligible kernel. A nil due
// allows capacity eviction before the idle timeout. gated reports that
// the conversation gate was acquired for the caller; otherwise background
// preparation holds it, which never touches the kernel, so the kernel is idle.
// Caller holds kernelMu; e.mu protects the session map and last-used timestamps.
func (e *Engine) idleKernelLocked(due func(string, *session) bool, skipped map[string]bool) (string, *session, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var chosen *session
	var chosenID string
	chosenGated := false
	for id, s := range e.sessions {
		if s.kernel == nil || skipped[id] || (due != nil && !due(id, s)) {
			continue
		}
		gated := false
		if !s.prep {
			select {
			case s.gate <- struct{}{}:
				gated = true
			default:
				continue
			}
		}
		if chosen == nil || s.lastUsed.Before(chosen.lastUsed) || (s.lastUsed.Equal(chosen.lastUsed) && id < chosenID) {
			if chosenGated {
				<-chosen.gate
			}
			chosenID, chosen, chosenGated = id, s, gated
		} else if gated {
			<-s.gate
		}
	}
	return chosenID, chosen, chosenGated
}

// errPreparationEnded aborts an eviction without the gate whose preparation
// released it before the kernel was detached; the kernel stays resident.
var errPreparationEnded = errors.New("preparation ended before eviction")

// evictKernelLocked requires kernelMu and either the victim's conversation gate
// (gated) or that background preparation holds it. Without the gate, any later
// gate holder needs kernelMu to use the kernel, so Save sees an idle kernel;
// the kernel is detached under e.mu only while preparation still holds the gate.
// A successful Save is not durable until PutState succeeds. Never discard live
// state merely because a checkpoint attempt failed.
func (e *Engine) evictKernelLocked(ctx context.Context, id string, s *session, reason string, gated bool) error {
	worker := s.kernel
	checkpoint, err := worker.Save(ctx)
	var data []byte
	if err == nil {
		data, err = kernel.EncodeCheckpoint(checkpoint)
	}
	if err == nil {
		if e.Store == nil {
			err = errors.New("canonical store unavailable")
		} else {
			err = e.Store.PutState(ctx, "kernel/"+id, data)
		}
	}
	if err != nil {
		err = fmt.Errorf("kernel %s checkpoint failed; eviction aborted: %w", id, err)
		slog.Error("kernel eviction checkpoint failed", "conversation", id, "reason", reason, "error", err)
		return err
	}
	e.mu.Lock()
	detached := gated || s.prep
	if detached {
		s.kernel, s.restored = nil, nil
	}
	e.mu.Unlock()
	if !detached {
		return errPreparationEnded
	}
	if err = worker.Close(); err != nil {
		err = fmt.Errorf("close evicted kernel %s: %w", id, err)
		slog.Error("kernel eviction close failed", "conversation", id, "error", err)
		return err
	}
	slog.Info("kernel evicted", "conversation", id, "reason", reason, "omitted", checkpoint.Omitted)
	return nil
}
