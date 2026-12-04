package provider

import (
	"errors"
	"fmt"
	"testing"
)

func TestFailureClassAndOverflow(t *testing.T) {
	overloaded := fmt.Errorf("compaction: %w", &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 529, overloaded_error)"})
	overflow := &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 400, invalid_request_error, context_overflow)"}
	unsupported := errors.New("provider failed (agy_summary_unsupported): Stead does not compact agy conversations; agy compacts its own session")
	for _, c := range []struct {
		err      error
		class    string
		overflow bool
	}{
		{overloaded, "provider_failed: HTTP 529, overloaded_error", false},
		{overflow, "provider_failed: HTTP 400, invalid_request_error, context_overflow", true},
		{&bridgeFailure{"invalid_completion", "Provider returned invalid text"}, "invalid_completion", false},
		{&bridgeFailure{"output_limit", "Provider stopped at the output token limit"}, "output_limit", false},
		{errors.New("provider failed (output_limit): claude CLI stopped at the output token limit"), "output_limit", false},
		{unsupported, "agy_summary_unsupported", false},
		{errors.New("goal usage: disk full"), "", false},
	} {
		if got := FailureClass(c.err); got != c.class || ContextOverflow(c.err) != c.overflow {
			t.Errorf("%v: class %q overflow %v", c.err, got, ContextOverflow(c.err))
		}
	}
}
