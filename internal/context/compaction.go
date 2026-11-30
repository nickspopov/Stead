package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/store"
)

// CompactionError describes rejected output without retaining generated text.
// Attempts counts summary calls in the complete Build or Compact operation.
type CompactionError struct {
	Kind         string `json:"kind"`
	SummaryBytes int    `json:"summaryBytes"`
	LimitBytes   int    `json:"limitBytes"`
	Attempts     int    `json:"attempts"`
	Through      int64  `json:"through"`
}

func (e *CompactionError) Error() string {
	return fmt.Sprintf("compaction summary %s: received %d UTF-8 bytes, limit %d bytes, after %d attempts (through message %d)", e.Kind, e.SummaryBytes, e.LimitBytes, e.Attempts, e.Through)
}

// CompactionAttempt contains operational measurements only, never source,
// summary, requested focus, or provider error text.
type CompactionAttempt struct {
	Status       string `json:"status"`
	Kind         string `json:"kind,omitempty"`
	SummaryBytes int    `json:"summaryBytes"`
	LimitBytes   int    `json:"limitBytes"`
	Attempts     int    `json:"attempts"`
	Through      int64  `json:"through"`
	Error        string `json:"error,omitempty"`
	// CompletedNS is set when a completed summary is committed; zero for
	// failures and for receipts written before it existed.
	CompletedNS int64 `json:"completedNs,omitempty"`
	// FinishedNS is when the attempt completed or failed; zero for receipts
	// written before it existed.
	FinishedNS int64 `json:"finishedNs,omitempty"`
}

type StateReader interface {
	GetState(context.Context, string) (json.RawMessage, error)
}

// ReadLastCompaction can be used without memory or a provider, including from a
// read-only store when foreground context assembly cannot run.
func ReadLastCompaction(ctx context.Context, state StateReader, id string) (CompactionAttempt, error) {
	var attempt CompactionAttempt
	if id == "" {
		return attempt, errors.New("empty conversation ID")
	}
	raw, err := state.GetState(ctx, "context:compaction:"+id)
	if err != nil {
		return attempt, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &attempt); err != nil {
			return CompactionAttempt{}, errors.New("invalid persisted compaction receipt")
		}
	}

	return attempt, nil
}

func safeCompactionError(attempt CompactionAttempt) string {
	switch attempt.Kind {
	case "empty", "oversized":
		return (&CompactionError{Kind: attempt.Kind, SummaryBytes: attempt.SummaryBytes, LimitBytes: attempt.LimitBytes, Attempts: attempt.Attempts, Through: attempt.Through}).Error()
	case "canceled":
		return "Compaction canceled; previous projection preserved."
	case "provider":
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

func invalidSummary(text string, limit, attempts int, through int64) *CompactionError {
	kind := ""
	if strings.TrimSpace(text) == "" {
		kind = "empty"
	} else if len(text) > limit {
		kind = "oversized"
	}
	if kind == "" {
		return nil
	}
	return &CompactionError{Kind: kind, SummaryBytes: len(text), LimitBytes: limit, Attempts: attempts, Through: through}
}

// summaryRepairPrompt repeats the same complete source prefix, not the invalid
// reply. Measured feedback is trusted host data; source/focus remain untrusted.
func summaryRepairPrompt(old summary, messages []store.Message, limit int, instructions string, invalid *CompactionError) (string, error) {
	prompt, err := summaryPrompt(old, messages, max(1, limit/2), instructions)
	if err != nil {
		return "", err
	}
	feedback := fmt.Sprintf("Retry: %s; received %d UTF-8 bytes, limit %d. Return nonempty text.\n", invalid.Kind, invalid.SummaryBytes, limit)
	return feedback + prompt, nil
}
