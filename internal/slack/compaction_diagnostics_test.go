package slack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/store"
)

func TestForegroundCompactionFailureIsSafeAndDelivered(t *testing.T) {
	cause := &contextmanager.CompactionError{Kind: "empty", Attempts: 1}
	h := &testHandler{respond: func(context.Context, string, string) (string, error) {
		return "private partial answer", fmt.Errorf("private provider token: %w", cause)
	}}
	s := newTestService(t, h, apiFixture(t).URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	accept(t, s, event("compaction-failure", "100", "", "continue"))
	eventually(t, func() bool { return countState(t, s.ledger, "inbox", "failed") == 1 })
	delivery, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the summary was empty", "summary calls: 1", "Source history was preserved", "No automatic tool replay", "stead context status"} {
		if !strings.Contains(delivery.Text, want) {
			t.Fatalf("missing %q: %s", want, delivery.Text)
		}
	}
	if strings.Contains(delivery.Text, "private") {
		t.Fatalf("private content leaked: %s", delivery.Text)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestExecutionFailureDoesNotExposePrivateErrors(t *testing.T) {
	for _, err := range []error{
		errors.New("private credential or transcript"),
		fmt.Errorf("private wrapper: %w", &contextmanager.CompactionError{Kind: "private provider response"}),
	} {
		if got := executionFailure(err); strings.Contains(got, "private") {
			t.Fatalf("leaked error: %s", got)
		}
	}
}

// runFailure mirrors the engine's typed failure without importing the engine.
type runFailure struct {
	label string
	err   error
}

func (f runFailure) Error() string      { return f.err.Error() }
func (f runFailure) Unwrap() error      { return f.err }
func (f runFailure) RunFailure() string { return f.label }

func TestForegroundFailureNamesOnlySafeStage(t *testing.T) {
	h := &testHandler{respond: func(context.Context, string, string) (string, error) {
		return "", runFailure{store.FailureModelProvider, errors.New("provider failed: private UPSTREAM run-7f3a")}
	}}
	s := newTestService(t, h, apiFixture(t).URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	accept(t, s, event("typed-failure", "100", "", "continue"))
	eventually(t, func() bool { return countState(t, s.ledger, "inbox", "failed") == 1 })
	delivery, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Text != "Execution failed (model/provider). Check local diagnostics; no automatic replay was attempted." {
		t.Fatalf("unexpected failure text: %s", delivery.Text)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, label := range []string{"model/provider UPSTREAM run-7f3a", "model/UPSTREAM", ""} {
		if got := executionFailure(runFailure{label, errors.New("UPSTREAM")}); got != "Execution failed. Check local diagnostics; no automatic replay was attempted." {
			t.Fatalf("label %q rendered: %s", label, got)
		}
	}
	if got := executionFailure(runFailure{store.FailureHostInstructions, errors.New("UPSTREAM")}); !strings.Contains(got, "Agent window, section Instructions") || strings.Contains(got, "UPSTREAM") {
		t.Fatalf("host/instructions failure text: %q", got)
	}
	wrapped := runFailure{store.FailureContextSummary, fmt.Errorf("private: %w", &contextmanager.CompactionError{Kind: "empty", Attempts: 2})}
	if got := executionFailure(wrapped); !strings.Contains(got, "the summary was empty") || strings.Contains(got, "private") {
		t.Fatalf("compaction response changed: %s", got)
	}
}
