package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The script logs its PID, ignores SIGTERM, then plays steps: a number sleeps, an object is written as a frame.
const scriptedBridge = `import json, os, signal, sys, time
sys.stdin.readline()
with open(os.environ["STARTS"], "a") as f:
    f.write(str(os.getpid()) + "\n")
signal.signal(signal.SIGTERM, signal.SIG_IGN)
for step in json.loads(os.environ["STEPS"]) or []:
    if isinstance(step, (int, float)):
        time.sleep(step)
    else:
        sys.stdout.write(json.dumps(step) + "\n")
        sys.stdout.flush()
signal.pause()
`

func scripted(t *testing.T, steps ...any) (*Bridge, func() []int) {
	t.Helper()
	dir := t.TempDir()
	script, starts := filepath.Join(dir, "bridge.py"), filepath.Join(dir, "starts")
	if err := os.WriteFile(script, []byte(scriptedBridge), 0600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{Node: boundaryPython(t), Script: script, Env: []string{"STARTS=" + starts, "STEPS=" + string(encoded)}}
	return b, func() []int {
		data, _ := os.ReadFile(starts)
		var pids []int
		for _, line := range strings.Fields(string(data)) {
			pid, _ := strconv.Atoi(line)
			pids = append(pids, pid)
		}
		return pids
	}
}

func setModelWait(t *testing.T, warn, timeout time.Duration) {
	savedWarn, savedTimeout := modelWaitWarn, modelWaitTimeout
	modelWaitWarn, modelWaitTimeout = warn, timeout
	t.Cleanup(func() { modelWaitWarn, modelWaitTimeout = savedWarn, savedTimeout })
}

var progressFrame = map[string]any{"id": "request-1", "progress": true}
var answerFrame = map[string]any{"id": "request-1", "ok": true, "result": map[string]any{"text": "answer", "toolCalls": []any{}}}

func TestBridgeReportsLateModelUntilFirstOutput(t *testing.T) {
	setModelWait(t, 100*time.Millisecond, 5*time.Second)
	b, _ := scripted(t, 0.4, progressFrame, 0.3, answerFrame)
	var calls []bool
	var ended time.Time
	req := requestFixture()
	onWait := func(late bool) {
		calls = append(calls, late)
		if !late {
			ended = time.Now()
		}
	}
	result, err := b.Complete(WithModelWait(context.Background(), onWait), req)
	if err != nil || result.Text != "answer" {
		t.Fatalf("completion failed: %+v %v", result, err)
	}
	if !slices.Equal(calls, []bool{true, false}) {
		t.Fatalf("calls = %v", calls)
	}
	// false came with the progress frame, not with the answer 300 ms later.
	if time.Since(ended) < 150*time.Millisecond {
		t.Fatal("wait did not end until the answer")
	}
}

func TestBridgeFirstOutputDisarmsStallTimeout(t *testing.T) {
	setModelWait(t, time.Second, 300*time.Millisecond)
	b, _ := scripted(t, progressFrame, 0.6, answerFrame)
	var calls []bool
	req := requestFixture()
	onWait := func(late bool) { calls = append(calls, late) }
	if result, err := b.Complete(WithModelWait(context.Background(), onWait), req); err != nil || result.Text != "answer" {
		t.Fatalf("completion failed: %+v %v", result, err)
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestBridgeStalledAttemptFailsOnceAndReapsChild(t *testing.T) {
	setModelWait(t, 50*time.Millisecond, 300*time.Millisecond)
	b, starts := scripted(t)
	var calls []bool
	req := requestFixture()
	onWait := func(late bool) { calls = append(calls, late) }
	started := time.Now()
	_, err := b.Complete(WithModelWait(context.Background(), onWait), req)
	if !errors.Is(err, ErrFirstOutputTimeout) || FailureClass(err) != "first_output_timeout" {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("stall took %v", elapsed)
	}
	if !slices.Equal(calls, []bool{true, false}) {
		t.Fatalf("calls = %v", calls)
	}
	pids := starts()
	if len(pids) != 1 {
		t.Fatalf("attempts = %v, want one without retry", pids)
	}
	if err = syscall.Kill(pids[0], 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("child %d is still live or unreaped: %v", pids[0], err)
	}
}

func TestBridgeCancelWhileLateEndsWait(t *testing.T) {
	setModelWait(t, 50*time.Millisecond, 5*time.Second)
	b, _ := scripted(t)
	ctx, cancel := context.WithCancel(context.Background())
	req := requestFixture()
	var calls []bool
	onWait := func(late bool) {
		calls = append(calls, late)
		if late {
			cancel()
		}
	}
	if _, err := b.Complete(WithModelWait(ctx, onWait), req); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(calls, []bool{true, false}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestBridgeStallTimeoutCoversOnlyCompletions(t *testing.T) {
	setModelWait(t, 50*time.Millisecond, 100*time.Millisecond)
	b, _ := scripted(t, 0.4, map[string]any{"id": "request-1", "ok": true, "result": map[string]any{}})
	if err := b.ValidateModel(context.Background(), "kimi-coding", "k3", ""); err != nil {
		t.Fatal(err)
	}
}

// The preload replaces the bridge's fetch with a local Anthropic stream: headers, message_start and
// keepalive pings, then, unless FAKE_STALL is set, a text block after a delay.
const fakeAnthropicFetch = `import { appendFileSync } from "node:fs";
appendFileSync(process.env.FAKE_PIDS, process.pid + "\n");
const sse = (type, data) => "event: " + type + "\ndata: " + JSON.stringify(data) + "\n\n";
const tick = (ms) => new Promise((r) => setTimeout(r, ms));
globalThis.fetch = async (url, init) => new Response(new ReadableStream({ async start(c) {
  const send = (s) => c.enqueue(new TextEncoder().encode(s));
  send(sse("message_start", { type: "message_start", message: { id: "msg_fixture", type: "message", role: "assistant",
    model: "claude-sonnet-4-6", content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 1, output_tokens: 0 } } }));
  if (process.env.FAKE_STALL) { for (;;) { send(sse("ping", { type: "ping" })); await tick(50); } }
  await tick(400);
  send(sse("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } }));
  send(sse("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "answer" } }));
  await tick(300);
  send(sse("content_block_stop", { type: "content_block_stop", index: 0 }));
  send(sse("message_delta", { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } }));
  send(sse("message_stop", { type: "message_stop" }));
  c.close();
} }), { headers: { "content-type": "text/event-stream" } });
`

func nodeBridgeWithFakeUpstream(t *testing.T, extraEnv ...string) (*Bridge, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is not installed; run provider npm tests to verify the pinned bridge")
	}
	script, err := filepath.Abs("../../provider/bridge.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(script), "node_modules", "@earendil-works", "pi-ai", "package.json")); err != nil {
		t.Skip("provider dependencies absent; run npm ci --ignore-scripts in provider")
	}
	dir := t.TempDir()
	preload, pids := filepath.Join(dir, "fetch.mjs"), filepath.Join(dir, "pids")
	if err = os.WriteFile(preload, []byte(fakeAnthropicFetch), 0600); err != nil {
		t.Fatal(err)
	}
	env := append([]string{"PATH=" + os.Getenv("PATH"), "NODE_OPTIONS=--import=" + preload, "FAKE_PIDS=" + pids,
		"ANTHROPIC_API_KEY=synthetic-test-only"}, extraEnv...)
	return &Bridge{Node: node, Script: script, Env: env}, pids
}

func anthropicFixture() Request {
	return Request{Provider: "anthropic", Model: "claude-sonnet-4-6", System: "system", Messages: []Message{{Role: "user", Text: "hello"}}}
}

func TestNodeBridgeFirstOutputEndsModelWait(t *testing.T) {
	setModelWait(t, 150*time.Millisecond, 5*time.Second)
	b, _ := nodeBridgeWithFakeUpstream(t)
	var calls []bool
	var ended time.Time
	req := anthropicFixture()
	onWait := func(late bool) {
		calls = append(calls, late)
		if !late {
			ended = time.Now()
		}
	}
	result, err := b.Complete(WithModelWait(context.Background(), onWait), req)
	if err != nil || result.Text != "answer" {
		t.Fatalf("completion failed: %+v %v", result, err)
	}
	if !slices.Equal(calls, []bool{true, false}) {
		t.Fatalf("calls = %v", calls)
	}
	// The wait ended with the first text delta, 300 ms before the message completed.
	if gap := time.Since(ended); gap < 150*time.Millisecond {
		t.Fatalf("wait ended only %v before the result", gap)
	}
}

func TestNodeBridgeKeepaliveOnlyStreamTimesOutAndReapsChild(t *testing.T) {
	setModelWait(t, 100*time.Millisecond, 3*time.Second)
	b, pidFile := nodeBridgeWithFakeUpstream(t, "FAKE_STALL=1")
	var calls []bool
	req := anthropicFixture()
	onWait := func(late bool) { calls = append(calls, late) }
	if _, err := b.Complete(WithModelWait(context.Background(), onWait), req); !errors.Is(err, ErrFirstOutputTimeout) {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(calls, []bool{true, false}) {
		t.Fatalf("calls = %v", calls)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(data))
	if len(pids) != 1 {
		t.Fatalf("bridge processes = %v, want one without retry", pids)
	}
	pid, _ := strconv.Atoi(pids[0])
	if err = syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("bridge %d is still live or unreaped: %v", pid, err)
	}
}
