package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeClaude replays recorded stream-json. Its native sessions are empty
// transcript files where the CLI keeps them. FAKE_CLAUDE_EXTRA adds an
// assistant event Stead did not ask for after the fixture. {"_await": id} waits for the host's
// control_response; {"_await_user": true} waits for the next user turn;
// {"_sleep": s} stalls; {"_exit": n} exits as a crash. A user message with a
// uuid counts as part of the next model request, unless
// FAKE_CLAUDE_HOLDS_MESSAGES keeps it for a turn of its own.
const fakeClaude = `import json, os, re, signal, sys, time
log = open(os.environ["FAKE_CLAUDE_LOG"], "a")
def record(kind, value):
    log.write(json.dumps({"kind": kind, "value": value}) + "\n"); log.flush()
args = sys.argv[1:]
if args == ["--version"]:
    print(os.environ.get("FAKE_CLAUDE_VERSION", "2.1.355") + " (Claude Code)"); sys.exit(0)
if args == ["auth", "status"]:
    print(os.environ.get("FAKE_CLAUDE_AUTH", '{"loggedIn": true, "authMethod": "claude.ai", "subscriptionType": "max", "email": "owner@example.invalid"}'))
    sys.exit(int(os.environ.get("FAKE_CLAUDE_AUTH_EXIT", "0")))
record("argv", args)
record("pid", os.getpid())
record("env", sorted(k for k in os.environ if k not in ("FAKE_CLAUDE_LOG", "FAKE_CLAUDE_FIXTURE", "__CF_USER_TEXT_ENCODING")))
record("system", open(args[args.index("--system-prompt-file") + 1]).read())
name = re.sub("[^A-Za-z0-9]", "-", os.path.realpath(os.getcwd()))
if len(name) > 200:
    import hashlib
    name = name[:200] + "-" + hashlib.sha256(name.encode()).hexdigest()[:8]
record("config", os.environ.get("CLAUDE_CONFIG_DIR", ""))
project = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR") or os.path.join(os.environ["HOME"], ".claude"), "projects", name)
transcript = None
if "--resume" in args:
    transcript = os.path.join(project, args[args.index("--resume") + 1] + ".jsonl")
    if os.environ.get("FAKE_CLAUDE_RESUME_FAIL") or not os.path.exists(transcript):
        print(json.dumps({"type": "result", "subtype": "error_during_execution", "is_error": True, "num_turns": 0})); sys.exit(1)
if "--session-id" in args:
    transcript = os.path.join(project, args[args.index("--session-id") + 1] + ".jsonl")
    if os.path.exists(transcript):
        sys.exit(1)
    os.makedirs(project, exist_ok=True); open(transcript, "w").close()
unrecorded = {"type": "assistant", "message": {"id": "msg_unrecorded", "model": "claude-haiku-5-5", "content": [{"type": "text", "text": "An answer Stead never asked for."}]}}
def flush(*_):
    # FAKE_CLAUDE_TERM_FLUSH: a last model record written while shutting down.
    open(transcript, "a").write(json.dumps(unrecorded) + "\n")
    sys.stdout.write(json.dumps(unrecorded) + "\n"); sys.stdout.flush()
    os._exit(0)
if os.environ.get("FAKE_CLAUDE_TERM_FLUSH"):
    signal.signal(signal.SIGTERM, flush)
if os.environ.get("FAKE_CLAUDE_GRANDCHILD"):
    import subprocess
    child = subprocess.Popen([sys.executable, "-c", "import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); print(flush=True); time.sleep(60)"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE)
    child.stdout.readline()
    record("grandchild", child.pid)
if os.environ.get("FAKE_CLAUDE_STUCK"):
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    record("pid", os.getpid())
    time.sleep(60)
def ended(how):
    # The real CLI settles an open call and asks the model again on its way out.
    fd = os.open(os.environ["FAKE_CLAUDE_LOG"], os.O_WRONLY | os.O_APPEND)
    os.write(fd, (json.dumps({"kind": "ended", "value": how}) + "\n").encode()); os.close(fd)
if os.environ.get("FAKE_CLAUDE_COMMAND"):
    # A tool's command and what that started, each in a session of its own.
    import subprocess, threading
    sleep = [sys.executable, "-c", "import time; time.sleep(60)"]
    command = subprocess.Popen([sys.executable, "-c", "import subprocess, time; print(subprocess.Popen(%r, start_new_session=True).pid, flush=True); time.sleep(60)" % sleep], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, start_new_session=True)
    record("pid", command.pid); record("pid", int(command.stdout.readline()))
    threading.Thread(target=lambda: (command.wait(), ended("command")), daemon=True).start()
if os.environ.get("FAKE_CLAUDE_SLOW_EXIT"):
    signal.signal(signal.SIGTERM, lambda *_: None)
elif not os.environ.get("FAKE_CLAUDE_TERM_FLUSH"):
    signal.signal(signal.SIGTERM, lambda *_: (ended("SIGTERM"), os._exit(143)))
def emit(event):
    sys.stdout.write(json.dumps(event) + "\n"); sys.stdout.flush()
queued = []
def frames():
    for line in sys.stdin:
        frame = json.loads(line); record("frame", frame)
        if frame["type"] == "user" and "uuid" in frame:
            queued.append(frame["uuid"])
            emit({"type": "command_lifecycle", "command_uuid": frame["uuid"], "state": "queued"})
        yield frame
    ended("end of input")
    if os.environ.get("FAKE_CLAUDE_SLOW_EXIT"):
        time.sleep(60)
stdin = frames()
for frame in stdin:
    if frame["type"] == "control_request":
        status = frame["request"]["subtype"] == "mcp_status"
        refused = os.environ.get("FAKE_CLAUDE_NO_HOOKS") and "hooks" in frame["request"]
        emit({"type": "control_response", "response": {"subtype": "error" if refused else "success", "request_id": frame["request_id"], "response": json.loads(os.environ["FAKE_CLAUDE_SERVERS"]) if status else {}}})
    elif frame["type"] == "user" and frame.get("shouldQuery") is False:
        if os.environ.get("FAKE_CLAUDE_TOOLS"):
            emit({"type": "system", "subtype": "init", "tools": json.loads(os.environ["FAKE_CLAUDE_TOOLS"])})
        emit({"type": "result", "subtype": "success", "is_error": False, "num_turns": int(os.environ.get("FAKE_CLAUDE_ACK_TURNS", "0")), "usage": {"input_tokens": 0, "output_tokens": 0}})
    elif frame["type"] == "user":
        break
for line in open(os.environ["FAKE_CLAUDE_FIXTURE"]):
    event = json.loads(line)
    if "_await" in event:
        for reply in stdin:
            if reply.get("type") == "control_response" and reply["response"]["request_id"] == event["_await"]:
                break
    elif "_await_user" in event:
        for frame in stdin:
            if frame.get("type") == "user":
                break
    elif "_sleep" in event:
        time.sleep(event["_sleep"])
    elif "_exit" in event:
        sys.exit(event["_exit"])
    else:
        while queued and event.get("status") == "requesting" and not os.environ.get("FAKE_CLAUDE_HOLDS_MESSAGES"):
            emit({"type": "command_lifecycle", "command_uuid": queued.pop(0), "state": "started"})
        emit(event)
if os.environ.get("FAKE_CLAUDE_EXTRA"):
    emit(unrecorded)
for _ in stdin:
    pass
if os.environ.get("FAKE_CLAUDE_TERM_FLUSH"):
    flush()
`

type fakeLog struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

func fakeClaudeCLI(t *testing.T, fixture string, env ...string) (*ClaudeCLI, func() []fakeLog) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!"+boundaryPython(t)+"\n"+fakeClaude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	logPath := filepath.Join(dir, "log.jsonl")
	fixturePath := fixture
	if !filepath.IsAbs(fixture) {
		var err error
		if fixturePath, err = filepath.Abs(filepath.Join("testdata", "claude", fixture+".jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	environ := append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "USER=owner", "ANTHROPIC_API_KEY=must-not-pass", "FAKE_CLAUDE_LOG=" + logPath, "FAKE_CLAUDE_FIXTURE=" + fixturePath}, env...)
	cli := &ClaudeCLI{Command: "claude", Env: append(ClaudeCLIEnvironment(environ), "FAKE_CLAUDE_LOG="+logPath, "FAKE_CLAUDE_FIXTURE="+fixturePath)}
	cli.Env = append(cli.Env, env...)
	// Provider work dirs go to a per-test TMPDIR, so leftovers are visible here
	// and never mixed with another process's stead-claude-* dirs.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(func() {
		cli.Close()
		if left, _ := filepath.Glob(filepath.Join(tmp, "stead-claude-*")); len(left) > 0 {
			t.Errorf("provider left work dirs: %v", left)
		}
	})
	return cli, func() []fakeLog {
		data, err := os.ReadFile(logPath)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var rows []fakeLog
		complete := string(data[:strings.LastIndexByte(string(data), '\n')+1])
		for _, line := range strings.Split(strings.TrimSpace(complete), "\n") {
			if line == "" {
				continue
			}
			var row fakeLog
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		return rows
	}
}

func claudeRequest(messages ...Message) Request {
	if len(messages) == 0 {
		messages = []Message{{Role: "user", Text: "Compute 6*7 using python_repl."}}
	}
	return Request{Provider: ClaudeCLIProvider, Model: "haiku", System: "You are Stead.", Messages: messages}
}

func logged(rows []fakeLog, kind string) []json.RawMessage {
	var values []json.RawMessage
	for _, row := range rows {
		if row.Kind == kind {
			values = append(values, row.Value)
		}
	}
	return values
}

func TestClaudeCLIToolUseReturnedWithoutConversation(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	result, err := cli.Complete(context.Background(), claudeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "toolu_fx172a3beff6e5dd7ba6e021" || result.ToolCalls[0].Name != "python_repl" || string(result.ToolCalls[0].Arguments) != `{"code":"print(6*7)"}` {
		t.Fatalf("calls = %+v", result.ToolCalls)
	}
	if result.Usage == nil || result.Usage.Input != 2 || result.Usage.CacheWrite != 1072 || result.Usage.CacheRead != 0 || result.Usage.Output != 61 || result.Usage.TotalTokens != 2+1072+61 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	var envelope struct {
		Provider string       `json:"provider"`
		Model    string       `json:"model"`
		Message  claudeNative `json:"message"`
	}
	if err = json.Unmarshal(result.ProviderData, &envelope); err != nil {
		t.Fatal(err)
	}
	m := envelope.Message
	if envelope.Provider != ClaudeCLIProvider || envelope.Model != "haiku" || m.Model != "haiku" || m.NativeModel != "claude-haiku-5-5" || m.ClaudeCodeVersion != "2.1.332" || m.StopReason != "toolUse" || len(m.Content) != 1 {
		t.Fatalf("envelope = %+v", envelope)
	}
	if strings.Contains(string(m.Content[0]), "caller") {
		t.Fatalf("CLI annotation kept: %s", m.Content[0])
	}
	rows := logs()
	var permission []map[string]any
	for _, raw := range logged(rows, "frame") {
		var frame struct {
			Type     string         `json:"type"`
			Response map[string]any `json:"response"`
		}
		_ = json.Unmarshal(raw, &frame)
		if frame.Type == "control_response" {
			if inner, ok := frame.Response["response"].(map[string]any); ok && inner["behavior"] != nil {
				permission = append(permission, inner)
			}
		}
	}
	// Without a conversation the held permission is never answered; the process is reaped.
	if len(permission) != 0 {
		t.Fatalf("permission answers = %v", permission)
	}
	assertGone(t, rows)
	var argv []string
	_ = json.Unmarshal(logged(rows, "argv")[0], &argv)
	for _, want := range []string{"--safe-mode", "--no-session-persistence", "--strict-mcp-config", "--disable-slash-commands", "--include-partial-messages"} {
		if !slices.Contains(argv, want) {
			t.Fatalf("argv lacks %s: %v", want, argv)
		}
	}
	if i := slices.Index(argv, "--tools"); i < 0 || argv[i+1] != "" {
		t.Fatalf("built-in tools not disabled: %v", argv)
	}
	if i := slices.Index(argv, "--settings"); i < 0 || argv[i+1] != `{"crossSessionInbound":"refuse"}` {
		t.Fatalf("messages of other claude sessions not refused: %v", argv)
	}
	if slices.Contains(argv, "--effort") {
		t.Fatalf("unrequested effort: %v", argv)
	}
	var env []string
	_ = json.Unmarshal(logged(rows, "env")[0], &env)
	if slices.Contains(env, "ANTHROPIC_API_KEY") || !slices.Contains(env, "USER") || !slices.Contains(env, "CLAUDE_CODE_MAX_RETRIES") {
		t.Fatalf("env = %v", env)
	}
	var system string
	_ = json.Unmarshal(logged(rows, "system")[0], &system)
	if system != "You are Stead." {
		t.Fatalf("system = %q", system)
	}
}

func TestClaudeCLITextReplaysHistory(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "text")
	native := `{"version":1,"provider":"claude-cli","model":"haiku","message":{"role":"assistant","provider":"claude-cli","model":"haiku","api":"claude-cli-stream-json","content":[{"type":"thinking","thinking":"","signature":"sig-1"},{"type":"tool_use","id":"toolu_native","name":"mcp__stead__python_repl","input":{"code":"print(6*7)"}}],"stopReason":"toolUse"}}`
	req := claudeRequest(
		Message{Role: "user", Text: "Compute 6*7."},
		Message{Role: "assistant", ProviderData: json.RawMessage(native)},
		Message{Role: "assistant", ToolCallID: "toolu_native", ToolName: "python_repl", Arguments: `{"code":"print(6*7)"}`},
		Message{Role: "tool", ToolCallID: "toolu_native", ToolName: "python_repl", Text: "41"},
		Message{Role: "user", Text: "And plus one?"},
		Message{Role: "assistant", Text: "Checking.", ToolCallID: "call_x|fc_y", ToolName: "python_repl", Arguments: `{"code":"print(42)"}`},
		Message{Role: "tool", ToolCallID: "call_x|fc_y", ToolName: "python_repl", Text: "42"},
	)
	req.Thinking = "high"
	result, err := cli.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.ServedModel != "claude-haiku-5-5" {
		t.Fatalf("served model = %q", result.ServedModel)
	}
	if len(result.ToolCalls) != 0 || !strings.Contains(result.Text, "42") || result.Usage == nil || result.Usage.CacheRead != 1183 || result.Usage.Output != 157 {
		t.Fatalf("result = %+v usage=%+v", result, result.Usage)
	}
	var frames []struct {
		Type        string        `json:"type"`
		ShouldQuery *bool         `json:"shouldQuery"`
		Message     claudeMessage `json:"message"`
	}
	for _, raw := range logged(logs(), "frame") {
		var f struct {
			Type        string        `json:"type"`
			ShouldQuery *bool         `json:"shouldQuery"`
			Message     claudeMessage `json:"message"`
		}
		_ = json.Unmarshal(raw, &f)
		if f.Type == "user" || f.Type == "assistant" {
			frames = append(frames, f)
		}
	}
	if len(frames) != 5 {
		t.Fatalf("frames = %+v", frames)
	}
	for i, wantType := range []string{"user", "assistant", "user", "assistant", "user"} {
		query := frames[i].ShouldQuery
		if frames[i].Type != wantType || (wantType == "user" && i < 4) != (query != nil && !*query) {
			t.Fatalf("frame %d = %+v", i, frames[i])
		}
	}
	native0, _ := json.Marshal(frames[1].Message.Content)
	if !strings.Contains(string(native0), `"signature":"sig-1"`) {
		t.Fatalf("native replay lost signature: %s", native0)
	}
	merged, _ := json.Marshal(frames[2].Message.Content)
	if !strings.Contains(string(merged), `"tool_use_id":"toolu_native"`) || !strings.Contains(string(merged), "And plus one?") {
		t.Fatalf("tool result and user text not merged: %s", merged)
	}
	canonical, _ := json.Marshal(frames[3].Message.Content)
	if !strings.Contains(string(canonical), `"id":"call_x_fc_y"`) || !strings.Contains(string(canonical), claudeToolName) {
		t.Fatalf("canonical call = %s", canonical)
	}
}

func TestClaudeCLIEffortFlag(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "text")
	req := claudeRequest()
	req.Thinking = "xhigh"
	if _, err := cli.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	var argv []string
	_ = json.Unmarshal(logged(logs(), "argv")[0], &argv)
	if i := slices.Index(argv, "--effort"); i < 0 || argv[i+1] != "xhigh" {
		t.Fatalf("argv = %v", argv)
	}
}

// The plan's limit is a limit failure with its reset time, is not retried and
// has no text of the CLI.
func TestClaudeCLIPlanLimit(t *testing.T) {
	shortenRetries(t)
	cli, logs := fakeClaudeCLI(t, "error")
	_, err := cli.Complete(context.Background(), claudeRequest())
	if !LimitFailure(err) || FailureClass(err) != "provider_failed: usage limit, five_hour, resets 2026-11-29T07:00:00Z" || strings.Contains(err.Error(), "hit your") {
		t.Fatalf("err = %v", err)
	}
	if n := modelRequests(logs()); n != 1 {
		t.Fatalf("asked %d times", n)
	}
}

// A refusal ends the step without a result, whatever the model wrote before
// it, and the next step replays the history in a new session.
func TestClaudeCLIRefusal(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join("testdata", "claude", "parked.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(recorded), "\n")
	start, called := strings.Join(lines[:8], ""), strings.Join(lines[:13], "")
	if !strings.Contains(called, `"can_use_tool"`) || strings.Contains(called, `"message_delta"`) {
		t.Fatal("fixture no longer ends with the tool call at line 13")
	}
	errorEvent := func(stop, details string) string {
		return `{"type":"assistant","message":{"id":"msg_cli","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"private explanation of a refusal"}],"stop_reason":"` +
			stop + `","stop_details":` + details + `},"error":"invalid_request","parent_tool_use_id":null}` + "\n"
	}
	delta := func(details string) string {
		return `{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":` + details + `},"usage":{"output_tokens":3}}}` + "\n"
	}
	result := `{"type":"result","subtype":"success","is_error":true,"num_turns":1}` + "\n"
	cyber := `{"type":"refusal","category":"cyber","explanation":"private explanation"}`
	for name, c := range map[string]struct{ stream, class string }{
		"error event":        {start + errorEvent("refusal", cyber) + delta(cyber) + result, "provider_refusal: cyber"},
		"result only":        {start + `{"type":"result","stop_reason":"refusal"}` + "\n", "provider_refusal: refusal"},
		"after a tool call":  {called + delta(`null`) + result, "provider_refusal: refusal"},
		"unknown category":   {called + errorEvent("refusal", `{"type":"refusal","category":"private explanation"}`) + result, "provider_refusal: refusal"},
		"refusal only named": {start + errorEvent("stop_sequence", "null") + result, "provider_failed: invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "refusal.jsonl")
			if err := os.WriteFile(fixture, []byte(c.stream), 0o600); err != nil {
				t.Fatal(err)
			}
			cli, logs := fakeClaudeCLI(t, "text", "FAKE_CLAUDE_FIXTURE="+fixture)
			db, conversation := sessionStore(t)
			cli.Home, cli.Sessions = t.TempDir(), db
			ctx := context.Background()
			req := claudeRequest()
			req.Conversation = conversation
			got, err := cli.Complete(ctx, req)
			if FailureClass(err) != c.class || got.Text != "" || got.ToolCalls != nil || got.ProviderData != nil {
				t.Fatalf("result = %+v, err = %v", got, err)
			}
			if !strings.HasPrefix(c.class, "provider_refusal") {
				return
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatalf("upstream text in %v", err)
			}
			rows := logs()
			if permissions, _ := hostFrames(rows); len(permissions) != 0 || len(cli.Parked()) != 0 {
				t.Fatalf("permissions = %v, parked = %v", permissions, cli.Parked())
			}
			assertGone(t, rows)
			refused, _, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider)
			text, err := filepath.Abs(filepath.Join("testdata", "claude", "text.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			cli.Env = append(cli.Env, "FAKE_CLAUDE_FIXTURE="+text)
			req.Messages = append(req.Messages, Message{Role: "user", Text: "Go on."})
			if got, err = cli.Complete(ctx, req); err != nil || got.Text == "" {
				t.Fatalf("next step = %+v, %v", got, err)
			}
			processes := perProcess(logs())
			next, _, _ := db.CLISession(ctx, conversation, ClaudeCLIProvider)
			if len(processes) != 2 || flag(argvOf(processes[1]), "--resume") != "" || next.SessionID == refused.SessionID || transcriptOf(t, cli, refused.SessionID) != "" {
				t.Fatalf("processes = %d, refused session %q, next %q", len(processes), refused.SessionID, next.SessionID)
			}
		})
	}
}

func TestClaudeCLIToolsDisabledRejectsCall(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "parked")
	req := claudeRequest()
	req.ToolsDisabled, req.Purpose = true, "summary"
	if _, err := cli.Complete(context.Background(), req); err == nil || !strings.Contains(err.Error(), "tools when disabled") {
		t.Fatalf("err = %v", err)
	}
}

func TestClaudeCLICancelTerminatesProcess(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "cancel")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := cli.Complete(ctx, claudeRequest()); done <- err }()
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, raw := range logged(logs(), "pid") {
			_ = json.Unmarshal(raw, &pid)
		}
	}
	if pid == 0 {
		t.Fatal("fake CLI never started")
	}
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Complete did not return after cancellation")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("cancellation took %s", time.Since(started))
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("fake CLI %d still exists: %v", pid, err)
	}
}

func TestClaudeCLICancelEscalatesWhenStuck(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "cancel", "FAKE_CLAUDE_STUCK=1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// The replay frame exceeds the pipe buffer, so the write blocks on a CLI that never reads.
	go func() {
		_, err := cli.Complete(ctx, claudeRequest(Message{Role: "user", Text: strings.Repeat("x", 4<<20)}))
		done <- err
	}()
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, raw := range logged(logs(), "pid") {
			_ = json.Unmarshal(raw, &pid)
		}
	}
	if pid == 0 {
		t.Fatal("fake CLI never started")
	}
	time.Sleep(200 * time.Millisecond)
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("Complete stayed blocked after cancellation")
	}
	elapsed := time.Since(started)
	if elapsed > 5500*time.Millisecond {
		t.Fatalf("cancellation took %s", elapsed)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("fake CLI %d still exists: %v", pid, err)
	}
	t.Logf("SIGTERM-ignoring CLI killed %s after cancel", elapsed)
}

func TestClaudeCLIHistoryValidation(t *testing.T) {
	for name, messages := range map[string][]Message{
		"ends with assistant": {{Role: "user", Text: "hi"}, {Role: "assistant", Text: "hello"}},
		"unanswered call":     {{Role: "user", Text: "hi"}, {Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"1"}`}, {Role: "user", Text: "next"}},
		"unknown result":      {{Role: "user", Text: "hi"}, {Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: "1"}},
		"foreign envelope":    {{Role: "user", Text: "hi"}, {Role: "assistant", ProviderData: json.RawMessage(`{"version":1,"provider":"anthropic","model":"haiku","message":{"api":"anthropic-messages"}}`)}, {Role: "user", Text: "x"}},
		"extra argument":      {{Role: "user", Text: "hi"}, {Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"1","x":2}`}, {Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: "1"}},
	} {
		if _, err := claudeHistory(claudeRequest(messages...)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClaudeCLIStatusAndValidation(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, "text")
	status, err := cli.Status(context.Background())
	if err != nil || status != (ClaudeCLIStatus{Version: "2.1.355", Tested: true, LoggedIn: true, AuthMethod: "claude.ai", SubscriptionType: "max"}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err = cli.ValidateAuthorization(context.Background(), ClaudeCLIProvider, "fable", "max"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"gpt-5", ""}, {"sonnet", "minimal"}} {
		if err = cli.ValidateModel(context.Background(), ClaudeCLIProvider, bad[0], bad[1]); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	untested, _ := fakeClaudeCLI(t, "text", "FAKE_CLAUDE_VERSION=2.2.0", `FAKE_CLAUDE_AUTH={"loggedIn": false}`, "FAKE_CLAUDE_AUTH_EXIT=1")
	status, err = untested.Status(context.Background())
	if err != nil || status.Tested || status.LoggedIn || status.Version != "2.2.0" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err = untested.ValidateAuthorization(context.Background(), ClaudeCLIProvider, "haiku", ""); err == nil || !strings.Contains(err.Error(), "claude_cli_logged_out") {
		t.Fatalf("err = %v", err)
	}
}

func TestRouterResolvesClaudeCLI(t *testing.T) {
	router := &Router{Bridge: fakeBridge(t, `{"id":"request-1","ok":true,"result":[{"provider":"anthropic","id":"claude-sonnet-x","name":"Sonnet","contextWindow":200000,"input":["text"],"reasoning":true}]}`+"\n"), Claude: &ClaudeCLI{}, Agy: &Agy{Command: filepath.Join(t.TempDir(), "missing-agy")}}
	for selector, want := range map[string]string{"claude-cli/opus": "claude-cli/opus", "opus": "claude-cli/opus", "claude-sonnet-x": "anthropic/claude-sonnet-x"} {
		p, m, err := router.ResolveModel(context.Background(), selector)
		if err != nil || p+"/"+m != want {
			t.Fatalf("%s → %s/%s, %v", selector, p, m, err)
		}
	}
}

func TestClaudeCLIStopKillsProcessGroup(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked", "FAKE_CLAUDE_GRANDCHILD=1")
	if _, err := cli.Complete(context.Background(), conversationRequest(nil)); err != nil {
		t.Fatal(err)
	}
	var grandchild int
	_ = json.Unmarshal(logged(logs(), "grandchild")[0], &grandchild)
	started := time.Now()
	cli.Close()
	// Close returns only after the group is empty; a daemon exiting right after it leaves no descendant.
	// A killed grandchild may linger as a zombie (EPERM on macOS) until launchd reaps it.
	gone := time.Now().Add(time.Second)
	for syscall.Kill(grandchild, 0) != syscall.ESRCH && time.Now().Before(gone) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(grandchild, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("Close returned while SIGTERM-ignoring grandchild %d is alive: %v", grandchild, err)
	}
	assertGone(t, logs())
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("Close took %s", elapsed)
	}
	t.Logf("Close returned %s after stop, grandchild gone", time.Since(started))
}
