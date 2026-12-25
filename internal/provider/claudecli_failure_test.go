package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shortenRetries(t *testing.T) {
	saved := transientRetryDelays
	transientRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { transientRetryDelays = saved })
}

// modelRequests counts the user messages that make the CLI ask the model.
func modelRequests(rows []fakeLog) int {
	n := 0
	for _, raw := range logged(rows, "frame") {
		var frame claudeFrame
		if json.Unmarshal(raw, &frame) == nil && frame.Type == "user" && frame.ShouldQuery == nil {
			n++
		}
	}
	return n
}

// What claude 2.1.355 sent for these errors of a local server.
const (
	overloadedError = `"error":"server_error","api_error_status":529,"api_error_type":"overloaded_error","api_error_params":{"server_message":"private text"}`
	throttledError  = `"error":"rate_limit","api_error_status":429,"api_error_type":"rate_limit_error","api_error_params":{"server_message":"private text"}`
	droppedError    = `"error":"server_error","api_error":"connection_failed","api_error_params":{"connection":"network","connection_code":"ECONNRESET"}`
	tooLongError    = `"error":"invalid_request","api_error_status":400,"api_error":"prompt_too_long","api_error_type":"invalid_request_error"`
	blockedError    = `"error":"invalid_request","api_error":"prompt_too_long"`
)

func failedRequest(fields string) string {
	return `{"type":"system","subtype":"status","status":"requesting"}
{"type":"assistant","message":{"id":"msg_cli","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"private text"}],"stop_reason":"stop_sequence"},"parent_tool_use_id":null,` + fields + `}
{"type":"result","subtype":"success","is_error":true,"num_turns":1,"stop_reason":"stop_sequence"}
`
}

// failureFixture starts the CLI, plays the parts with a wait for the next user
// message between them, and ends with the answer of text.jsonl.
func failureFixture(t *testing.T, parts ...string) string {
	t.Helper()
	recorded, err := os.ReadFile(filepath.Join("testdata", "claude", "text.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(recorded), "\n")
	start, answer := strings.Join(lines[:7], ""), strings.Join(lines[7:], "")
	if !strings.Contains(lines[6], `"init"`) {
		t.Fatal("text.jsonl no longer has the init event at line 7")
	}
	path := filepath.Join(t.TempDir(), "failure.jsonl")
	if err = os.WriteFile(path, []byte(start+strings.Join(append(parts, answer), `{"_await_user":true}`+"\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeCLIRetriesTransientFailures(t *testing.T) {
	shortenRetries(t)
	begun := `{"type":"stream_event","event":{"type":"message_start"}}` + "\n"
	overloaded, throttled := failedRequest(overloadedError), failedRequest(throttledError)
	for name, c := range map[string]struct {
		parts    []string
		requests int
		class    string
		limit    bool
	}{
		"overload then answer":        {[]string{overloaded}, 2, "", false},
		"lost connection then answer": {[]string{failedRequest(droppedError), failedRequest(`"error":"server_error","api_error":"connection_failed"`)}, 3, "", false},
		"overload to the end":         {[]string{overloaded, overloaded, overloaded}, 3, "provider_failed: HTTP 529, overloaded_error", false},
		"passing limit to the end":    {[]string{throttled, throttled, throttled}, 3, "provider_failed: HTTP 429, rate_limit_error", true},
		"unannounced output":          {[]string{`{"type":"assistant","message":{"id":"msg_1","model":"claude-haiku-5-5","content":[{"type":"text","text":"Half"}]},"parent_tool_use_id":null}` + "\n" + overloaded}, 1, "claude_cli_failed: HTTP 529, overloaded_error", false},
		"output then overload":        {[]string{begun + overloaded}, 1, "claude_cli_failed: HTTP 529, overloaded_error", false},
	} {
		t.Run(name, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, failureFixture(t, c.parts...))
			result, err := cli.Complete(context.Background(), conversationRequest(nil))
			if FailureClass(err) != c.class || LimitFailure(err) != c.limit || (err == nil) != (result.Text != "") {
				t.Fatalf("result = %+v, err = %v", result, err)
			}
			if err != nil && strings.Contains(err.Error(), "private") {
				t.Fatalf("upstream text in %v", err)
			}
			rows := logs()
			if n := modelRequests(rows); n != c.requests || len(logged(rows, "argv")) != 1 {
				t.Fatalf("%d requests, %d processes", n, len(logged(rows, "argv")))
			}
			for _, raw := range logged(rows, "frame")[1:] {
				if strings.Contains(string(raw), `"type": "user"`) && !strings.Contains(string(raw), "6*7") && !strings.Contains(string(raw), `"content": []`) {
					t.Fatalf("a retry added to the conversation: %s", raw)
				}
			}
			if parked := len(cli.Parked()); (parked == 1) != (err == nil) {
				t.Fatalf("parked = %d after %v", parked, err)
			}
		})
	}
}

// Only known names of the CLI's fields enter a failure, and no other word can
// cause a retry, a compaction or the label of a limit.
func TestClaudeCLIFailureNames(t *testing.T) {
	for _, c := range []struct {
		fields, kind string
		output       bool
		want         string
	}{
		{`"api_error_status":400,"api_error_type":"private_customer_42","api_error":"private_word"`, "invalid_request", false, "provider_failed: HTTP 400"},
		{`"api_error_type":"api_error_weird"`, "server_error", false, "provider_failed: server_error"},
		{`"api_error_type":"context_overflow","api_error":"terminated"`, "ECONNRESET", false, "provider_failed: other"},
		{`"api_error_type":"usage_limit_reached","api_error":"context_overflow"`, "HTTP 429", false, "provider_failed: other"},
		{`"api_error_type":"context_overflow","api_error":"context_overflow"`, "unknown", true, "claude_cli_failed: unknown"},
		{`"api_error_status":400,"api_error":"prompt_too_long"`, "invalid_request", true, "claude_cli_failed: HTTP 400, prompt_too_long"},
	} {
		var e claudeAPIError
		if err := json.Unmarshal([]byte("{"+c.fields+"}"), &e); err != nil {
			t.Fatal(err)
		}
		err := e.failure(c.kind, c.output)
		var failure *bridgeFailure
		if FailureClass(err) != c.want || !errors.As(err, &failure) || failure.transient() || LimitFailure(err) || SignInFailure(err) || ContextOverflow(err) {
			t.Errorf("%s output %v: %v", c.fields, c.output, err)
		}
	}
	for fields, want := range map[string]string{
		`"api_error":"usage_limit_reached","api_error_params":{"rate_limit_info":{"rateLimitType":"private_plan"}}`: "provider_failed: usage limit",
		`"api_error":"connection_failed","api_error_params":{"connection_code":"private_host"}`:                     "provider_failed: Connection error",
	} {
		var e claudeAPIError
		if err := json.Unmarshal([]byte("{"+fields+"}"), &e); err != nil {
			t.Fatal(err)
		}
		if got := FailureClass(e.failure("unknown", false)); got != want {
			t.Errorf("%s: %q", fields, got)
		}
	}
}

// The end of a turn has names of its own.
func TestClaudeCLIUnknownEnd(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, failureFixture(t, `{"type":"result","subtype":"private_context_overflow","is_error":true,"num_turns":1}`+"\n"))
	if _, err := cli.Complete(context.Background(), claudeRequest()); err == nil || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), "(other)") {
		t.Fatalf("err = %v", err)
	}
}

func TestClaudeCLIStopEndsRetryWait(t *testing.T) {
	saved := transientRetryDelays
	transientRetryDelays = []time.Duration{time.Hour}
	t.Cleanup(func() { transientRetryDelays = saved })
	cli, logs := fakeClaudeCLI(t, failureFixture(t, failedRequest(overloadedError)))
	ctx, cancel := context.WithCancel(context.Background())
	started := time.Now()
	time.AfterFunc(time.Second, cancel)
	if _, err := cli.Complete(ctx, conversationRequest(nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 4*time.Second {
		t.Fatalf("ended after %v", elapsed)
	}
	if n := modelRequests(logs()); n != 1 || len(cli.Parked()) != 0 {
		t.Fatalf("%d requests, parked %v", n, cli.Parked())
	}
	assertGone(t, logs())
}

// A full context is the overflow failure that the engine compacts for. The
// compacted history then starts one new session.
func TestClaudeCLIContextOverflow(t *testing.T) {
	for name, fields := range map[string]string{"refused by the API": tooLongError, "refused by the CLI": blockedError} {
		t.Run(name, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, failureFixture(t, failedRequest(fields)))
			db, conversation := sessionStore(t)
			cli.Home, cli.Sessions = t.TempDir(), db
			req := claudeRequest(Message{Role: "user", Text: "Long story."}, Message{Role: "assistant", Text: "Noted."}, Message{Role: "user", Text: "Go on."})
			req.Conversation = conversation
			if _, err := cli.Complete(context.Background(), req); !ContextOverflow(err) || strings.Contains(err.Error(), "private") {
				t.Fatalf("err = %v", err)
			}
			assertGone(t, logs())
			if n := modelRequests(logs()); n != 1 {
				t.Fatalf("%d requests before the compaction", n)
			}
			full, _, _ := db.CLISession(context.Background(), conversation, ClaudeCLIProvider)
			text, err := filepath.Abs(filepath.Join("testdata", "claude", "text.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			cli.Env = append(cli.Env, "FAKE_CLAUDE_FIXTURE="+text)
			req.Messages = []Message{{Role: "user", Text: "Summary."}, {Role: "user", Text: "Go on."}}
			if _, err := cli.Complete(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			processes := perProcess(logs())
			compacted, _, _ := db.CLISession(context.Background(), conversation, ClaudeCLIProvider)
			if len(processes) != 2 || flag(argvOf(processes[1]), "--resume") != "" || compacted.SessionID == full.SessionID || modelRequests(processes[1]) != 1 {
				t.Fatalf("%d processes, session %s then %s", len(processes), full.SessionID, compacted.SessionID)
			}
		})
	}
}
