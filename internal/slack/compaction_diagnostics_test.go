package slack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
)

func TestForegroundCompactionFailureIsSafeAndDelivered(t *testing.T) {
	cause := &contextmanager.CompactionError{Kind: "oversized", SummaryBytes: 4100, LimitBytes: 4096, Attempts: 2}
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
	for _, want := range []string{"summary exceeded", "4100", "4096", "summary calls: 2", "Source history was preserved", "No automatic tool replay", "stead context status"} {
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
