package context

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestInvalidSummaryRepairAndDurableSuccess(t *testing.T) {
	for _, rejected := range []string{"  ", strings.Repeat("界", 101)} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("bytes%d_explicit%t", len(rejected), explicit), func(t *testing.T) {
				state := &fakeState{messages: longHistory()}
				original := append([]store.Message(nil), state.messages...)
				cfg := testConfig()
				if explicit {
					cfg.ContextTokens = 7000
				}
				calls := 0
				var initial string
				m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
					calls++
					if len(prompt) > cfg.ContextTokens-max(cfg.SummaryTokens, cfg.ReservedOutputTokens)-cfg.SafetyTokens {
						t.Fatal("request exceeds budget")
					}
					if calls == 1 {
						initial = prompt
						return rejected, nil
					}
					if calls == 2 {
						if prompt == initial || !strings.Contains(prompt, "at most 150 UTF-8 bytes") {
							t.Fatal("repair did not change target")
						}
						if strings.Contains(prompt, strings.Repeat("界", 101)) {
							t.Fatal("repair contains rejected response")
						}
						// Both requests carry exactly the same source and focus.
						firstSource := initial[strings.Index(initial, "\n\n")+2:]
						repairSource := prompt[strings.Index(prompt, "\n\n")+2:]
						if firstSource != repairSource {
							t.Fatal("repair changed source prefix")
						}
					}
					// The shorter target is a generation request, not a new
					// acceptance bound: this exceeds 150 but fits 300 bytes.
					return strings.Repeat("s", 180), nil
				}, cfg)
				var built Assembly
				var err error
				if explicit {
					built, err = m.CompactWithInstructions(context.Background(), "a", "base", "preserve pending work")
				} else {
					built, err = m.Build(context.Background(), "a", "base")
				}
				if err != nil || calls < 2 {
					t.Fatalf("repair failed: calls=%d err=%v", calls, err)
				}
				if !reflect.DeepEqual(state.messages, original) {
					t.Fatal("canonical history changed")
				}
				receipt, err := ReadLastCompaction(context.Background(), state, "a")
				if err != nil || receipt.Status != "completed" || receipt.Kind != "" || receipt.Error != "" || receipt.Attempts != calls || receipt.SummaryBytes != 180 || receipt.LimitBytes != 300 || receipt.Through != built.Manifest.SummaryThrough {
					t.Fatalf("receipt: %#v %v", receipt, err)
				}
				restarted, _ := manager(t, state, nil, cfg)
				read, err := restarted.LastCompaction(context.Background(), "a")
				if err != nil || read != receipt {
					t.Fatalf("receipt after restart: %#v %v", read, err)
				}
				before := append([]byte(nil), state.values["context:compaction:a"]...)
				if _, err = restarted.Inspect(context.Background(), "a", "base"); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, state.values["context:compaction:a"]) {
					t.Fatal("inspection modified receipt")
				}
			})
		}
	}
}

func TestRepeatedInvalidSummaryPreservesProjectionAndSafeReceipt(t *testing.T) {
	for _, tc := range []struct{ name, text, kind string }{
		{"empty", " \n", "empty"}, {"oversizedUnicode", strings.Repeat("界", 101), "oversized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &fakeState{messages: longHistory()}
			cfg := testConfig()
			cfg.ContextTokens = 7000
			seed, _ := manager(t, state, nil, cfg)
			if _, err := seed.Build(context.Background(), "a", "base"); err != nil {
				t.Fatal(err)
			}
			previous := append([]byte(nil), state.values["context:projection:a"]...)
			original := append([]store.Message(nil), state.messages...)
			calls := 0
			m, _ := manager(t, state, func(context.Context, string) (string, error) { calls++; return tc.text, nil }, cfg)
			_, err := m.Compact(context.Background(), "a", "base")
			var invalid *CompactionError
			if !errors.As(err, &invalid) || invalid.Kind != tc.kind || invalid.SummaryBytes != len(tc.text) || invalid.LimitBytes != 300 || invalid.Attempts != 2 || invalid.Through == 0 || calls != 2 {
				t.Fatalf("invalid diagnostic: %#v calls=%d err=%v", invalid, calls, err)
			}
			if !bytes.Equal(previous, state.values["context:projection:a"]) || !reflect.DeepEqual(original, state.messages) {
				t.Fatal("failed compaction changed projection/history")
			}
			receipt, err := m.LastCompaction(context.Background(), "a")
			if err != nil || receipt.Status != "failed" || receipt.Kind != tc.kind || receipt.Attempts != 2 || receipt.SummaryBytes != len(tc.text) || receipt.Error != invalid.Error() {
				t.Fatalf("receipt: %#v %v", receipt, err)
			}
			if strings.Contains(string(state.values["context:compaction:a"]), strings.Repeat("界", 101)) {
				t.Fatal("receipt contains summary")
			}
		})
	}
}

func TestOnlyOneRepairAcrossMultipleSummaryChunks(t *testing.T) {
	state := &fakeState{messages: longHistory()}
	cfg := testConfig()
	cfg.ContextTokens = 1700
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		if len(prompt) > cfg.ContextTokens-max(cfg.SummaryTokens, cfg.ReservedOutputTokens)-cfg.SafetyTokens {
			t.Fatal("repair exceeds original model input budget")
		}
		if calls == 2 {
			return "valid intermediate summary", nil
		}
		return "", nil
	}, cfg)
	_, err := m.Compact(context.Background(), "a", "base")
	var invalid *CompactionError
	if !errors.As(err, &invalid) || calls != 3 || invalid.Attempts != 3 {
		t.Fatalf("repair allowance reset between chunks: calls=%d err=%v", calls, err)
	}
	if state.values["context:projection:a"] != nil {
		t.Fatal("intermediate summary published")
	}
}

func TestSummaryProviderErrorsAndCancellationAreNotRetried(t *testing.T) {
	failure := errors.New("private provider response must not reach receipt")
	for _, kind := range []string{"provider", "cancelFirst", "cancelRepair", "providerRepair"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			state := &fakeState{messages: longHistory()}
			cfg := testConfig()
			cfg.ContextTokens = 7000
			calls := 0
			m, _ := manager(t, state, func(context.Context, string) (string, error) {
				calls++
				if kind == "provider" || kind == "providerRepair" && calls == 2 {
					return "", failure
				}
				if kind == "cancelFirst" || kind == "cancelRepair" && calls == 2 {
					cancel()
				}
				return "", nil
			}, cfg)
			_, err := m.Compact(ctx, "a", "base")
			expectedCalls := 1
			expectedKind := "provider"
			if strings.HasSuffix(kind, "Repair") {
				expectedCalls = 2
			}
			if strings.HasPrefix(kind, "cancel") {
				expectedKind = "canceled"
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			receipt, readErr := m.LastCompaction(context.Background(), "a")
			if readErr != nil || calls != expectedCalls || receipt.Attempts != calls || receipt.Kind != expectedKind || receipt.Status != "failed" {
				t.Fatalf("calls=%d receipt=%#v err=%v", calls, receipt, readErr)
			}
			if strings.Contains(string(state.values["context:compaction:a"]), "private provider") || state.values["context:projection:a"] != nil {
				t.Fatal("unsafe failure persistence")
			}
		})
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
		cfg.ContextTokens = 7000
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
	cfg.ContextTokens = 7000
	m, _ := manager(t, state, func(context.Context, string) (string, error) { return "", nil }, cfg)
	_, err := m.Compact(context.Background(), "a", "base")
	var invalid *CompactionError
	if !errors.As(err, &invalid) || !errors.Is(err, failure) {
		t.Fatalf("lost validation or storage cause: %v", err)
	}
}

func TestSummaryRequestsReserveProviderOutputAllowance(t *testing.T) {
	cfg := testConfig()
	cfg.ContextTokens, cfg.ReservedOutputTokens = 2300, 900
	state := &fakeState{messages: longHistory()}
	calls := 0
	m, _ := manager(t, state, func(_ context.Context, prompt string) (string, error) {
		calls++
		limit := cfg.ContextTokens - max(cfg.SummaryTokens, cfg.ReservedOutputTokens) - cfg.SafetyTokens
		if len(prompt) > limit {
			t.Fatalf("summary request %d exceeds input allowance %d", len(prompt), limit)
		}
		if calls == 1 {
			return "", nil
		}
		return "valid short summary", nil
	}, cfg)
	if _, err := m.Compact(context.Background(), "a", "base"); err != nil || calls < 2 {
		t.Fatalf("output reservation/repair: calls=%d err=%v", calls, err)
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

func TestDefaultSummaryLimitIs20KiB(t *testing.T) {
	cfg, err := normalizeConfig(Config{ContextTokens: 200000})
	if err != nil || cfg.SummaryTokens != 20480 {
		t.Fatalf("summary limit %d %v", cfg.SummaryTokens, err)
	}
	prompt, err := summaryPrompt(summary{}, nil, cfg.SummaryTokens, "")
	if err != nil || !strings.Contains(prompt, "at most 20480 UTF-8 bytes") {
		t.Fatalf("prompt does not state the limit: %.80s %v", prompt, err)
	}
}
