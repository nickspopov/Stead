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
		{&bridgeFailure{"claude_cli_failed", "The claude CLI's model request failed (context_overflow)", ""}, "claude_cli_failed: context_overflow", false},
		{errors.New("provider failed (claude_cli_failed): context_overflow"), "claude_cli_failed", false},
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

func TestRefusalRequiresStructuredFailure(t *testing.T) {
	failure := &bridgeFailure{"provider_refusal", "Provider declined the request (bio)", ""}
	if !IsRefusal(fmt.Errorf("model: %w", failure)) || failure.transient() || ContextOverflow(failure) || FailureClass(failure) != "provider_refusal: bio" {
		t.Fatal("expected a terminal refusal with a safe category")
	}
	if !IsRefusal(errors.Join(&bridgeFailure{"provider_failed", "context_overflow", ""}, failure)) {
		t.Fatal("an earlier overflow masked a refusal")
	}
	if IsRefusal(errors.New(failure.Error())) {
		t.Fatal("classified an unstructured error as a refusal")
	}
}

func TestSignInAndLimitFailures(t *testing.T) {
	failed := func(detail string) error {
		return &bridgeFailure{"provider_failed", "Provider request failed or was cancelled (" + detail + ")", ""}
	}
	for _, c := range []struct {
		err           error
		signIn, limit bool
		message       string
	}{
		{fmt.Errorf("create: %w", &bridgeFailure{"auth_required", "Not signed in.", ""}), true, false, "Not signed in."},
		{&bridgeFailure{"auth_refresh", "Not renewed.", ""}, true, false, "Not renewed."},
		{failed("HTTP 401, authentication_error"), true, false, ""},
		{errors.New("provider failed (claude_cli_logged_out): run claude auth login"), true, false, ""},
		{failed("HTTP 429, rate_limit_error"), false, true, ""},
		{failed("usage limit"), false, true, ""},
		{failed("rate_limit_error, usage limit"), false, true, ""},
		{failed("HTTP 500, api_error"), false, false, ""},
		{failed("HTTP 400, usage_limit_reached"), false, false, ""},
		{errors.Join(failed("HTTP 400, invalid_request_error, context_overflow"), failed("HTTP 401")), true, false, ""},
		// Only the bridge's own status counts, never upstream or foreign text.
		{&bridgeFailure{"provider_failed", "Provider request failed or was cancelled (HTTP 400, invalid_request_error)", "HTTP 401"}, false, false, ""},
		{errors.New("provider failed (provider_failed): text (HTTP 401)"), false, false, ""},
		{nil, false, false, ""},
	} {
		if SignInFailure(c.err) != c.signIn || LimitFailure(c.err) != c.limit || SignInMessage(c.err) != c.message {
			t.Errorf("%v: sign-in %v, limit %v, message %q", c.err, SignInFailure(c.err), LimitFailure(c.err), SignInMessage(c.err))
		}
	}
}
