package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CompactionError describes rejected output without retaining generated text.
// Attempts counts summary calls in the complete Build or Compact operation.
type CompactionError struct {
	Kind     string `json:"kind"`
	Attempts int    `json:"attempts"`
	Through  int64  `json:"through"`
}

func (e *CompactionError) Error() string {
	return fmt.Sprintf("compaction summary %s after %d attempts (through message %d)", e.Kind, e.Attempts, e.Through)
}

// CompactionAttempt contains operational measurements only, never source,
// summary, requested focus, or provider error text.
type CompactionAttempt struct {
	Status string `json:"status"`
	Kind   string `json:"kind,omitempty"`
	// Trigger is automatic, explicit or overflow; empty in older receipts.
	Trigger string `json:"trigger,omitempty"`
	// Class names a provider failure without upstream text.
	Class        string `json:"class,omitempty"`
	Model        string `json:"model,omitempty"`
	SummaryBytes int    `json:"summaryBytes"`
	// LimitBytes is the byte bound older builds enforced; zero now.
	LimitBytes int    `json:"limitBytes,omitempty"`
	Attempts   int    `json:"attempts"`
	Through    int64  `json:"through"`
	SummaryID  int64  `json:"summaryId,omitempty"`
	Error      string `json:"error,omitempty"`
	StartedNS  int64  `json:"startedNs,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
	// CompletedNS is set when a completed summary is committed; zero for
	// failures and for receipts written before it existed.
	CompletedNS int64 `json:"completedNs,omitempty"`
	// FinishedNS is when the attempt completed or failed; zero for receipts
	// written before it existed.
	FinishedNS int64 `json:"finishedNs,omitempty"`
}

func (a *CompactionAttempt) finish() {
	a.FinishedNS = time.Now().UnixNano()
	a.DurationMS = (a.FinishedNS - a.StartedNS) / int64(time.Millisecond)
}

// maxCompactionReceipts bounds the receipt history kept per conversation.
const maxCompactionReceipts = 20

// maxAutomaticFailures consecutive failed automatic compactions stop them.
const maxAutomaticFailures = 3

func withAttempt(history []CompactionAttempt, attempt CompactionAttempt) []CompactionAttempt {
	history = append(append([]CompactionAttempt(nil), history...), attempt)
	return history[max(0, len(history)-maxCompactionReceipts):]
}

// automaticFailures counts the failed automatic or overflow compactions since
// the last completed one; cancellations and explicit failures do not count.
func automaticFailures(history []CompactionAttempt) int {
	count := 0
	for i := len(history) - 1; i >= 0 && history[i].Status != "completed"; i-- {
		if history[i].Trigger != TriggerExplicit && history[i].Kind != "canceled" {
			count++
		}
	}
	return count
}

type StateReader interface {
	GetState(context.Context, string) (json.RawMessage, error)
}

// ReadCompactions returns a conversation's recent compaction receipts, oldest
// first. It can be used without memory or a provider, including from a
// read-only store. A receipt stored alone by older builds reads as one entry.
func ReadCompactions(ctx context.Context, state StateReader, id string) ([]CompactionAttempt, error) {
	if id == "" {
		return nil, errors.New("empty conversation ID")
	}
	raw, err := state.GetState(ctx, "context:compaction:"+id)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var history []CompactionAttempt
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		history = make([]CompactionAttempt, 1)
		err = json.Unmarshal(raw, &history[0])
	} else {
		err = json.Unmarshal(raw, &history)
	}
	if err != nil {
		return nil, errors.New("invalid persisted compaction receipt")
	}
	return history, nil
}

// ReadLastCompaction returns the newest receipt, zero when there is none.
func ReadLastCompaction(ctx context.Context, state StateReader, id string) (CompactionAttempt, error) {
	history, err := ReadCompactions(ctx, state, id)
	if err != nil || len(history) == 0 {
		return CompactionAttempt{}, err
	}
	return history[len(history)-1], nil
}

func safeCompactionError(attempt CompactionAttempt) string {
	switch attempt.Kind {
	case "empty":
		return (&CompactionError{Kind: attempt.Kind, Attempts: attempt.Attempts, Through: attempt.Through}).Error()
	case "canceled":
		return "Compaction canceled; previous projection preserved."
	case "provider":
		if attempt.Class == "output_limit" {
			return "Compaction summary stopped at the output token limit and was discarded; previous projection preserved."
		}
		if attempt.Class != "" {
			return "Compaction provider request failed (" + attempt.Class + "); previous projection preserved."
		}
		return "Compaction provider request failed; previous projection preserved."
	case "budget":
		return "Compaction input or retained context exceeds its budget; previous projection preserved."
	case "history":
		return "Compaction source history validation failed; previous projection preserved."
	case "storage":
		return "Compaction storage operation failed; previous projection preserved."
	default:
		return "Compaction failed; previous projection preserved."
	}
}

func (m *Manager) LastCompaction(ctx context.Context, id string) (CompactionAttempt, error) {
	unlock := m.lock(id)
	defer unlock()
	return ReadLastCompaction(ctx, m.state, id)
}
