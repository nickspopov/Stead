package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fakeBridgeScript = `import json, os, signal, socket, sys
request = json.loads(sys.stdin.readline())
mode = os.environ.get("FAKE_MODE", "response")
if mode == "capture":
    with open(os.environ["FAKE_CAPTURE"], "w") as f:
        json.dump({"request": request, "args": sys.argv[1:], "secret_inherited": "STEAD_BOUNDARY_UNSAFE_SECRET" in os.environ}, f)
elif mode == "cancel":
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    host, port = os.environ["FAKE_READY"].rsplit(":", 1)
    connection = socket.create_connection((host, int(port)))
    connection.sendall((str(os.getpid()) + "\n").encode())
    connection.close()
    signal.pause()
    sys.exit(99)
sys.stdout.write(os.environ.get("FAKE_RESPONSE", ""))
sys.stdout.flush()
`

func boundaryPython(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("STEAD_TEST_PYTHON"); path != "" {
		return path
	}
	path, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("set STEAD_TEST_PYTHON to the project CPython interpreter")
	}
	return path
}

func fakeBridge(t *testing.T, response string, extraEnv ...string) *Bridge {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake_bridge.py")
	if err := os.WriteFile(path, []byte(fakeBridgeScript), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"FAKE_RESPONSE=" + response}
	env = append(env, extraEnv...)
	return &Bridge{Node: boundaryPython(t), Script: path, Env: env}
}

func requestFixture() Request {
	return Request{Provider: "kimi-coding", Model: "k3", System: "system", Messages: []Message{{Role: "user", Text: "hello"}}}
}

func callFixture() map[string]any {
	return map[string]any{"id": "call-a", "name": "python_repl", "arguments": map[string]any{"code": "1 + 1"}}
}

func frame(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

func resultFrame(t *testing.T, result any) string {
	return frame(t, map[string]any{"id": "request-1", "ok": true, "result": result})
}

func TestBridgeRejectsMalformedOrIncompleteTerminalFrames(t *testing.T) {
	cases := map[string]string{
		"malformed JSON":      "{\"id\":\n",
		"empty stream":        "",
		"wrong correlation":   frame(t, map[string]any{"id": "another-request", "ok": true, "result": map[string]any{"text": "answer", "toolCalls": []any{}}}),
		"missing result":      frame(t, map[string]any{"id": "request-1", "ok": true}),
		"null result":         resultFrame(t, nil),
		"wrong result type":   resultFrame(t, "answer"),
		"empty result object": resultFrame(t, map[string]any{}),
		"missing text":        resultFrame(t, map[string]any{"toolCalls": []any{}}),
		"missing toolCalls":   resultFrame(t, map[string]any{"text": "answer"}),
		"null toolCalls":      resultFrame(t, map[string]any{"text": "answer", "toolCalls": nil}),
		"provider failure":    frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "auth_required", "message": "explicit setup needed"}}),
	}
	for name, response := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := fakeBridge(t, response).Complete(context.Background(), requestFixture())
			if err == nil {
				t.Fatalf("accepted invalid terminal result: %+v", result)
			}
			if result.Text != "" || len(result.ToolCalls) != 0 {
				t.Fatalf("error exposed partial result: %+v", result)
			}
		})
	}
}

func TestBridgeRetriesTransientProviderFailures(t *testing.T) {
	saved := transientRetryDelays
	transientRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { transientRetryDelays = saved })
	failure := func(message string) string {
		return frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "provider_failed", "message": message}})
	}
	ok := resultFrame(t, map[string]any{"text": "answer", "toolCalls": []any{}})
	cases := []struct {
		name      string
		responses []string
		calls     int
		succeeds  bool
	}{
		{"overload then success", []string{failure("Provider request failed or was cancelled (HTTP 529, overloaded_error)"), ok}, 2, true},
		{"rate limit until budget ends", []string{failure("Provider request failed or was cancelled (HTTP 429, rate_limit_error)")}, 3, false},
		{"bad request is not retried", []string{failure("Provider request failed or was cancelled (HTTP 400, invalid_request_error)")}, 1, false},
		{"unclassified failure is not retried", []string{failure("Provider request failed or was cancelled")}, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "import os, sys\nsys.stdin.readline()\ncount = os.path.join(" + strconv.Quote(dir) + ", 'n')\n" +
				"n = int(open(count).read()) if os.path.exists(count) else 0\nopen(count, 'w').write(str(n + 1))\n" +
				"responses = " + strconv.Quote(frame(t, c.responses)) + "\nimport json\nresponses = json.loads(responses)\nsys.stdout.write(responses[min(n, len(responses) - 1)])\n"
			path := filepath.Join(dir, "bridge.py")
			if err := os.WriteFile(path, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := (&Bridge{Node: boundaryPython(t), Script: path, Env: []string{}}).Complete(context.Background(), requestFixture())
			calls, _ := os.ReadFile(filepath.Join(dir, "n"))
			if string(calls) != strconv.Itoa(c.calls) || (err == nil) != c.succeeds {
				t.Fatalf("calls %s, err %v", calls, err)
			}
		})
	}
}

func TestBridgeValidatesEveryPythonToolCall(t *testing.T) {
	cases := map[string][]any{
		"duplicate IDs":   {callFixture(), callFixture()},
		"missing ID":      {map[string]any{"name": "python_repl", "arguments": map[string]any{"code": "1"}}},
		"unknown tool":    {map[string]any{"id": "a", "name": "shell", "arguments": map[string]any{"code": "1"}}},
		"missing code":    {map[string]any{"id": "a", "name": "python_repl", "arguments": map[string]any{}}},
		"null code":       {map[string]any{"id": "a", "name": "python_repl", "arguments": map[string]any{"code": nil}}},
		"numeric code":    {map[string]any{"id": "a", "name": "python_repl", "arguments": map[string]any{"code": 1}}},
		"extra argument":  {map[string]any{"id": "a", "name": "python_repl", "arguments": map[string]any{"code": "1", "shell": "bad"}}},
		"argument string": {map[string]any{"id": "a", "name": "python_repl", "arguments": "{\"code\":\"1\"}"}},
	}
	for name, calls := range cases {
		t.Run(name, func(t *testing.T) {
			response := resultFrame(t, map[string]any{"text": "partial", "toolCalls": calls})
			result, err := fakeBridge(t, response).Complete(context.Background(), requestFixture())
			if err == nil {
				t.Fatalf("accepted invalid call: %+v", result)
			}
			if result.Text != "" || len(result.ToolCalls) != 0 {
				t.Fatalf("error returned partial output: %+v", result)
			}
		})
	}
}

func TestBridgePreservesBatchOpaqueDataAndRequestBoundary(t *testing.T) {
	t.Setenv("STEAD_BOUNDARY_UNSAFE_SECRET", "must-not-be-inherited")
	capture := filepath.Join(t.TempDir(), "request.json")
	second := callFixture()
	second["id"] = "call-b"
	data := map[string]any{"version": 1, "provider": "kimi-coding", "model": "k3", "message": map[string]any{"reasoningSignature": "opaque"}}
	b := fakeBridge(t, resultFrame(t, map[string]any{"text": "", "toolCalls": []any{callFixture(), second}, "providerData": data}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	b.AuthFile = filepath.Join(t.TempDir(), "explicit-auth.json")
	req := requestFixture()
	req.Messages = append(req.Messages, Message{Role: "assistant", ProviderData: json.RawMessage(`{"version":1,"message":{"thinking":"opaque"}}`)})
	req.Messages[0].Images = json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`)
	req.Conversation = "conv-1"
	result, err := b.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ToolCalls) != 2 || result.ToolCalls[0].ID != "call-a" || result.ToolCalls[1].ID != "call-b" {
		t.Fatalf("batch lost ordering: %+v", result)
	}
	var decoded map[string]any
	if err = json.Unmarshal(result.ProviderData, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["message"].(map[string]any)["reasoningSignature"] != "opaque" {
		t.Fatal("opaque data dropped")
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Request struct {
			ID     string `json:"id"`
			Method string `json:"method"`
			Request
		}
		Args            []string
		SecretInherited bool `json:"secret_inherited"`
	}
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.SecretInherited {
		t.Fatal("bridge inherited unrelated parent environment")
	}
	if got.Request.ID != "request-1" || got.Request.Method != "complete" || got.Request.Model != "k3" || got.Request.System != "system" || got.Request.Conversation != "conv-1" {
		t.Fatalf("bad request: %+v", got)
	}
	if len(got.Request.Messages) != 2 || len(got.Request.Messages[0].Images) == 0 || len(got.Request.Messages[1].ProviderData) == 0 {
		t.Fatal("message context fields dropped")
	}
	if len(got.Args) != 2 || got.Args[0] != "--auth-file" || got.Args[1] != b.AuthFile {
		t.Fatalf("auth path not explicit: %+v", got.Args)
	}
}

func TestVideoViewSendsOnlyVideoParameters(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "request.json")
	video := json.RawMessage(`{"source_ref":"sediment://file_test","start":3}`)
	router := Router{Bridge: fakeBridge(t, resultFrame(t, video), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)}
	result, err := router.VideoView(context.Background(), video)
	if err != nil || string(result) != string(video) {
		t.Fatalf("view: %s %v", result, err)
	}
	data, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Request map[string]json.RawMessage }
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Request) != 3 || string(got.Request["method"]) != `"videoView"` || string(got.Request["id"]) != `"request-1"` || !json.Valid(got.Request["video"]) {
		t.Fatalf("unexpected video request: %s", data)
	}
	var args struct {
		Ref   string `json:"source_ref"`
		Start int
	}
	if err := json.Unmarshal(got.Request["video"], &args); err != nil || args.Ref != "sediment://file_test" || args.Start != 3 {
		t.Fatalf("video arguments: %+v %v", args, err)
	}
}

func TestBridgeToolsDisabledIsSentAndEnforced(t *testing.T) {
	req := requestFixture()
	req.ToolsDisabled = true
	capture := filepath.Join(t.TempDir(), "request.json")
	valid := fakeBridge(t, resultFrame(t, map[string]any{"text": "valid", "toolCalls": []any{}}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	if _, err := valid.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Request map[string]any
	}
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Request["toolsDisabled"] != true {
		t.Fatal("toolsDisabled was not transmitted")
	}
	if _, ok := got.Request["conversation"]; ok {
		t.Fatal("empty conversation was transmitted")
	}
	invalid := fakeBridge(t, resultFrame(t, map[string]any{"text": "bad", "toolCalls": []any{callFixture()}}))
	if _, err = invalid.Complete(context.Background(), req); err == nil {
		t.Fatal("disabled tools were accepted")
	}
}

func TestBridgeCancellationKillsAndReapsChildBeforeReturning(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b := fakeBridge(t, "", "FAKE_MODE=cancel", "FAKE_READY="+listener.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := b.Complete(ctx, requestFixture()); done <- e }()
	connection, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err = fmt.Fscanln(connection, &pid); err != nil {
		connection.Close()
		t.Fatal(err)
	}
	connection.Close()
	cancel()
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation not reported: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("provider child was not fenced")
	}
	if err = syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("child %d is still live or unreaped: %v", pid, err)
	}
	// A new call after cancellation cannot consume the old child's output.
	b.Env = []string{"FAKE_RESPONSE=" + resultFrame(t, map[string]any{"text": "new", "toolCalls": []any{}})}
	result, err := b.Complete(context.Background(), requestFixture())
	if err != nil || result.Text != "new" {
		t.Fatalf("post-cancel call failed: %+v %v", result, err)
	}
}

func TestBridgeAlreadyCancelledDoesNotStartProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &Bridge{Node: "/nonexistent/interpreter", Script: "/nonexistent/script"}
	if _, err := b.Complete(ctx, requestFixture()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBridgeFrameLimitAndSanitizedStderr(t *testing.T) {
	// The wire supports base64 images larger than bufio.Scanner's default 64 KiB.
	valid := resultFrame(t, map[string]any{"text": strings.Repeat("x", 128<<10), "toolCalls": []any{}})
	// Large fixtures are files, not environment values (avoids host argv/env limits).
	path := filepath.Join(t.TempDir(), "large.py")
	script := "import sys\nsys.stdin.readline()\nsys.stderr.write('SECRET_DIAGNOSTIC')\nsys.stdout.write(" + strconv.Quote(valid) + ")\n"
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	b := &Bridge{Node: boundaryPython(t), Script: path, Env: []string{}}
	result, err := b.Complete(context.Background(), requestFixture())
	if err != nil || len(result.Text) != 128<<10 {
		t.Fatalf("valid large frame failed: %v", err)
	}
	// Oversized frames must fail, not truncate into valid terminal output.
	oversized := "import sys\nsys.stdin.readline()\nsys.stderr.write('SECRET_DIAGNOSTIC')\nsys.stdout.write('x'*(17*1024*1024)+'\\n')\n"
	if err = os.WriteFile(path, []byte(oversized), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Complete(context.Background(), requestFixture()); err == nil || strings.Contains(err.Error(), "SECRET_DIAGNOSTIC") {
		t.Fatalf("bad framing/diagnostic error: %v", err)
	}
}

// The preflight sends the entire frame at the limit and nothing above it.
func TestBridgeRequestFrameBoundary(t *testing.T) {
	if MaxRequestFrameBytes != 64<<20 {
		t.Fatal("check the wire limit against MAX_REQUEST_FRAME_BYTES in provider/core.mjs")
	}
	sized := func(frameBytes int) Request {
		req := requestFixture()
		req.System = ""
		base, err := json.Marshal(bridgeRequest{ID: "request-1", Method: "complete", Request: &req})
		if err != nil {
			t.Fatal(err)
		}
		req.System = strings.Repeat("s", frameBytes-len(base))
		return req
	}
	capture := filepath.Join(t.TempDir(), "request.json")
	b := fakeBridge(t, resultFrame(t, map[string]any{"text": "ok", "toolCalls": []any{}}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	if _, err := b.Complete(context.Background(), sized(MaxRequestFrameBytes)); err != nil {
		t.Fatalf("request at the frame limit failed: %v", err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Request Request }
	if err = json.Unmarshal(raw, &got); err != nil || len(got.Request.System) != len(sized(MaxRequestFrameBytes).System) {
		t.Fatalf("request at the frame limit arrived incomplete: %v", err)
	}
	// A process that cannot start proves the oversized request fails before any write.
	unstarted := &Bridge{Node: "/nonexistent/interpreter", Script: "/nonexistent/script"}
	_, err = unstarted.Complete(context.Background(), sized(MaxRequestFrameBytes+1))
	want := fmt.Sprintf("provider failed (request_too_large): request frame is %d bytes, limit %d bytes", MaxRequestFrameBytes+1, MaxRequestFrameBytes)
	if !errors.Is(err, ErrRequestTooLarge) || !ContextOverflow(err) || err.Error() != want {
		t.Fatalf("oversized request error %v, want %q", err, want)
	}
}

func TestBridgeSendsDumpFileForConversationRequestsOnly(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "capture.json")
	bridge := fakeBridge(t, resultFrame(t, map[string]any{"text": "ok", "toolCalls": []any{}}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	bridge.DumpDir = "/dumps"
	sent := func(req Request) any {
		t.Helper()
		_, _ = bridge.Complete(context.Background(), req)
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Request map[string]any `json:"request"`
		}
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got.Request["dumpFile"]
	}
	req := requestFixture()
	req.Conversation = "c0ffee"
	if got := sent(req); got != "/dumps/c0ffee.json" {
		t.Fatalf("conversation request dumpFile %v", got)
	}
	summary := req
	summary.Purpose, summary.ToolsDisabled = "summary", true
	for name, other := range map[string]Request{"summary": summary, "no conversation": requestFixture(), "unsafe ID": {Provider: "kimi-coding", Model: "k3", Conversation: "../x"}} {
		if got := sent(other); got != nil {
			t.Fatalf("%s: dumpFile %v", name, got)
		}
	}
}
