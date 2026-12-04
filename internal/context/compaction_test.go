package context

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// A summary longer than the target is kept; only an empty one is rejected,
// without a repair call.
func TestLongSummaryIsKeptAndEmptySummaryFails(t *testing.T) {
	long := strings.Repeat("界", 3000)
	state := &fakeState{messages: longHistory()}
	calls := 0
	m, _ := manager(t, state, func(context.Context, string) (string, error) { calls++; return long, nil }, testConfig())
	built, err := m.Compact(context.Background(), "a", "base")
	receipt, _ := ReadLastCompaction(context.Background(), state, "a")
	if err != nil || calls != 1 || !strings.Contains(built.System, long) || receipt.Status != "completed" || receipt.SummaryBytes != len(long) || receipt.Attempts != 1 {
		t.Fatalf("long summary: calls %d receipt %#v %v", calls, receipt, err)
	}
	state = &fakeState{messages: longHistory()}
	calls = 0
	m, _ = manager(t, state, func(context.Context, string) (string, error) { calls++; return " \n", nil }, testConfig())
	_, err = m.Compact(context.Background(), "a", "base")
	var invalid *CompactionError
	receipt, _ = ReadLastCompaction(context.Background(), state, "a")
	if !errors.As(err, &invalid) || invalid.Kind != "empty" || calls != 1 || receipt.Status != "failed" || receipt.Kind != "empty" || receipt.Error != invalid.Error() || state.values["context:projection:a"] != nil {
		t.Fatalf("empty summary: calls %d receipt %#v %v", calls, receipt, err)
	}
}

func TestSummaryProviderErrorsAndCancellationAreNotRetried(t *testing.T) {
	failure := &SummaryFailure{Class: "provider_failed: HTTP 529, overloaded_error", Err: errors.New("private provider response must not reach receipt")}
	for _, kind := range []string{"provider", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			state := &fakeState{messages: longHistory()}
			calls := 0
			m, _ := manager(t, state, func(context.Context, string) (string, error) {
				calls++
				if kind == "provider" {
					return "", failure
				}
				cancel()
				return "", nil
			}, testConfig())
			_, err := m.Compact(ctx, "a", "base")
			expectedKind := "provider"
			if kind == "cancel" {
				expectedKind = "canceled"
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			receipt, readErr := m.LastCompaction(context.Background(), "a")
			if readErr != nil || calls != 1 || receipt.Attempts != 1 || receipt.Kind != expectedKind || receipt.Status != "failed" {
				t.Fatalf("calls=%d receipt=%#v err=%v", calls, receipt, readErr)
			}
			if strings.Contains(string(state.values["context:compaction:a"]), "private provider") || state.values["context:projection:a"] != nil {
				t.Fatal("unsafe failure persistence")
			}
		})
	}
}

// A summary cut at the output limit fails with its own class and is not used.
func TestTruncatedSummaryIsDiscardedWithItsClass(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	truncated := &SummaryFailure{Class: "output_limit", Err: errors.New("provider failed (output_limit): stopped at the output token limit")}
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "", truncated }, testConfig())
	_, err := m.Compact(context.Background(), "a", "base")
	receipt, _ := ReadLastCompaction(context.Background(), state, "a")
	if !errors.Is(err, truncated) || receipt.Class != "output_limit" || receipt.Status != "failed" || !strings.Contains(receipt.Error, "output token limit") || len(state.summaries) != 0 {
		t.Fatalf("truncated summary: %#v %v", receipt, err)
	}
}

type failingCompactionState struct {
	fakeState
	batchErr, receiptErr error
}

func (s *failingCompactionState) PutStates(ctx context.Context, values map[string]json.RawMessage) error {
	if s.batchErr != nil {
		return s.batchErr
	}
	return s.fakeState.PutStates(ctx, values)
}
func (s *failingCompactionState) AddSummary(ctx context.Context, r store.SummaryRecord, states func(int64) (map[string]json.RawMessage, error)) (int64, error) {
	if s.batchErr != nil {
		return 0, s.batchErr
	}
	return s.fakeState.AddSummary(ctx, r, states)
}
func (s *failingCompactionState) PutState(ctx context.Context, key string, value json.RawMessage) error {
	if strings.HasPrefix(key, "context:compaction:") && s.receiptErr != nil {
		return s.receiptErr
	}
	return s.fakeState.PutState(ctx, key, value)
}

func TestCompactionStorageFailuresNeverPublishSuccess(t *testing.T) {
	failure := errors.New("storage unavailable")
	for _, receiptFailure := range []bool{false, true} {
		state := &failingCompactionState{fakeState: fakeState{messages: longHistory()}, batchErr: failure}
		if receiptFailure {
			state.receiptErr = failure
		}
		cfg := testConfig()
		cfg.ContextTokens = 16000
		m, _ := manager(t, state, func(context.Context, string) (string, error) { return "valid", nil }, cfg)
		if _, err := m.Compact(context.Background(), "a", "base"); !errors.Is(err, failure) {
			t.Fatal(err)
		}
		if state.values["context:projection:a"] != nil {
			t.Fatal("failed transaction published projection")
		}
		receipt, err := m.LastCompaction(context.Background(), "a")
		if err != nil || receipt.Status == "completed" {
			t.Fatalf("false success: %#v %v", receipt, err)
		}
		if !receiptFailure && (receipt.Status != "failed" || receipt.Kind != "storage") {
			t.Fatalf("missing storage diagnostic: %#v", receipt)
		}
	}
	state := &failingCompactionState{fakeState: fakeState{messages: longHistory()}, receiptErr: failure}
	cfg := testConfig()
	cfg.ContextTokens = 16000
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "", nil }, cfg)
	_, err := m.Compact(context.Background(), "a", "base")
	var invalid *CompactionError
	if !errors.As(err, &invalid) || !errors.Is(err, failure) {
		t.Fatalf("lost validation or storage cause: %v", err)
	}
}

func TestSummaryRequestsReserveSummaryOutputAllowance(t *testing.T) {
	cfg := testConfig()
	cfg.SummaryOutputTokens = 9000
	state := &fakeState{messages: longHistory()}
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if limit := cfg.ContextTokens - cfg.SummaryOutputTokens - cfg.SafetyTokens; len(prompt) > limit {
			t.Fatalf("summary request %d exceeds input allowance %d", len(prompt), limit)
		}
		return "valid short summary", nil
	}, cfg)
	if _, err := m.Compact(context.Background(), "a", "base"); err != nil || calls < 2 {
		t.Fatalf("output reservation: calls=%d err=%v", calls, err)
	}
}

func TestCompactionReceiptRecordsCompletionAndFinishTime(t *testing.T) {
	ctx := context.Background()
	before := time.Now().UnixNano()
	state := &fakeState{messages: longHistory()}
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "summary", nil }, testConfig())
	if _, err := m.Compact(ctx, "a", "base"); err != nil {
		t.Fatal(err)
	}
	receipt, err := ReadLastCompaction(ctx, state, "a")
	if err != nil || receipt.Status != "completed" || receipt.CompletedNS < before || receipt.CompletedNS > time.Now().UnixNano() || receipt.FinishedNS != receipt.CompletedNS {
		t.Fatalf("completed receipt %#v %v", receipt, err)
	}
	state = &fakeState{messages: longHistory()}
	failing, _ := manager(t, state, func(context.Context, string) (string, error) { return "", errors.New("provider down") }, testConfig())
	if _, err = failing.Compact(ctx, "a", "base"); err == nil {
		t.Fatal("compaction with a failing provider succeeded")
	}
	if receipt, err = ReadLastCompaction(ctx, state, "a"); err != nil || receipt.Status != "failed" || receipt.CompletedNS != 0 || receipt.FinishedNS < before {
		t.Fatalf("failed receipt %#v %v", receipt, err)
	}
}

func TestSummaryPromptStatesTokenTarget(t *testing.T) {
	prompt, err := summaryPrompt(summary{}, []store.Message{{ID: 1, Role: "user", Text: "hello"}}, "")
	if err != nil || !strings.Contains(prompt, "Aim for about 5k tokens; if the material needs more, up to 20k tokens.") || strings.Contains(prompt, "UTF-8 bytes") {
		t.Fatalf("prompt does not state the token target: %v", err)
	}
}
