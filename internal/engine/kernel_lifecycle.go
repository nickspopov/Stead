package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

const (
	DefaultMaxKernels        = 16
	DefaultKernelIdleTimeout = 30 * time.Minute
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
		victimID, victim := e.idleKernelLocked(time.Time{}, nil)
		if victim == nil {
			return fmt.Errorf("%w (limit %d)", ErrKernelBusy, limit)
		}
		err := e.evictKernelLocked(ctx, victimID, victim, "capacity")
		<-victim.gate
		if err != nil {
			return err
		}
	}
	worker, err := kernel.StartInDirectory(ctx, config.Python, config.KernelScript, config.WorkingDirectory, config.KernelEnv...)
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
			err = worker.Restore(ctx, *restored)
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
	timeout := e.Config.KernelIdleTimeout
	if timeout <= 0 {
		timeout = DefaultKernelIdleTimeout
	}
	cutoff := time.Now().Add(-timeout)
	failed := make(map[string]bool)
	count := 0
	var result error
	for {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(result, err)
		}
		id, s := e.idleKernelLocked(cutoff, failed)
		if s == nil {
			return count, result
		}
		err := e.evictKernelLocked(ctx, id, s, "idle")
		<-s.gate
		if err != nil {
			failed[id] = true
			result = errors.Join(result, err)
		} else {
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

// idleKernelLocked returns the least-recently-used eligible kernel with its gate
// acquired. A zero cutoff allows capacity eviction before the idle timeout.
// Caller holds kernelMu; e.mu protects the session map and last-used timestamps.
func (e *Engine) idleKernelLocked(cutoff time.Time, skipped map[string]bool) (string, *session) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var chosen *session
	var chosenID string
	for id, s := range e.sessions {
		if s.kernel == nil || skipped[id] || (!cutoff.IsZero() && s.lastUsed.After(cutoff)) {
			continue
		}
		select {
		case s.gate <- struct{}{}:
			if chosen == nil || s.lastUsed.Before(chosen.lastUsed) || (s.lastUsed.Equal(chosen.lastUsed) && id < chosenID) {
				if chosen != nil {
					<-chosen.gate
				}
				chosenID, chosen = id, s
			} else {
				<-s.gate
			}
		default:
		}
	}
	return chosenID, chosen
}

// evictKernelLocked requires kernelMu and the victim's conversation gate.
// A successful Save is not durable until PutState succeeds. Never discard live
// state merely because a checkpoint attempt failed.
func (e *Engine) evictKernelLocked(ctx context.Context, id string, s *session, reason string) error {
	checkpoint, err := s.kernel.Save(ctx)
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
	if err = s.kernel.Close(); err != nil {
		err = fmt.Errorf("close evicted kernel %s: %w", id, err)
		slog.Error("kernel eviction close failed", "conversation", id, "error", err)
		return err
	}
	s.kernel, s.restored = nil, nil
	slog.Info("kernel evicted", "conversation", id, "reason", reason, "omitted", checkpoint.Omitted)
	return nil
}
