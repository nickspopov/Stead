package provider

import (
	"errors"
	"fmt"
	"testing"
)

func TestFailureClassAndOverflow(t *testing.T) {
	overloaded := fmt.Errorf("compaction: %w", &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 529, overloaded_error)", ""})
	overflow := &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 400, invalid_request_error, context_overflow)", ""}
	rejected := &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 400, invalid_request_error)", "messages.3.content.1.image: image dimensions exceed 2000 pixels; request timed out"}
	unsupported := errors.New("provider failed (agy_summary_unsupported): Stead does not compact agy conversations; agy compacts its own session")
	for _, c := range []struct {
		err      error
		class    string
		overflow bool
	}{
		{overloaded, "provider_failed: HTTP 529, overloaded_error", false},
		{overflow, "provider_failed: HTTP 400, invalid_request_error, context_overflow", true},
		{&bridgeFailure{"invalid_completion", "Provider returned invalid text", ""}, "invalid_completion", false},
		{&bridgeFailure{"output_limit", "Provider stopped at the output token limit", ""}, "output_limit", false},
		{errors.New("provider failed (output_limit): claude CLI stopped at the output token limit"), "output_limit", false},
		{rejected, "provider_failed: HTTP 400, invalid_request_error", false},
		{unsupported, "agy_summary_unsupported", false},
		{errors.New("goal usage: disk full"), "", false},
		{fmt.Errorf("compaction: %w", fmt.Errorf("%w: request frame is 9 bytes, limit 8 bytes", ErrRequestTooLarge)), "request_too_large", true},
		{&bridgeFailure{"frame_too_large", "Provider response exceeds frame limit", ""}, "frame_too_large", false},
		{errors.New("provider response framing: bufio.Scanner: token too long"), "", false},
	} {
		if got := FailureClass(c.err); got != c.class || ContextOverflow(c.err) != c.overflow {
			t.Errorf("%v: class %q overflow %v", c.err, got, ContextOverflow(c.err))
		}
	}
	if got, want := rejected.Error(), "provider failed (provider_failed): Provider request failed or was cancelled (HTTP 400, invalid_request_error): messages.3.content.1.image: image dimensions exceed 2000 pixels; request timed out"; got != want {
		t.Errorf("rejected error %q, want %q", got, want)
	}
	if ContextOverflow(&bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 400, invalid_request_error)", "image name context_overflow"}) {
		t.Error("upstream text must not trigger overflow compaction")
	}
	if rejected.transient() {
		t.Error("upstream text must not make a rejected request transient")
	}
}
