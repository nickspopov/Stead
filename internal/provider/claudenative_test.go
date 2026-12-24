package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nativeFixture builds the stream of a CLI that runs tools itself. Frame order
// and fields follow Claude Code 2.1.355.
type nativeFixture struct {
	lines []string
	n     int
}

func (f *nativeFixture) add(format string, args ...any) *nativeFixture {
	f.lines = append(f.lines, fmt.Sprintf(format, args...))
	return f
}

func (f *nativeFixture) init(tools string) *nativeFixture {
	return f.add(`{"type":"system","subtype":"init","claude_code_version":"2.1.332","tools":%s}`, tools)
}

func (f *nativeFixture) say(message, block string) *nativeFixture {
	return f.add(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":%q,"model":"claude-haiku-5-5","content":[%s]}}`, message, block)
}

func (f *nativeFixture) stop(reason string) *nativeFixture {
	f.add(`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"input_tokens":2,"output_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5}}}`, reason)
	return f.add(`{"type":"stream_event","event":{"type":"message_stop"}}`)
}

func (f *nativeFixture) ask(request string) *nativeFixture {
	f.n++
	return f.add(`{"type":"control_request","request_id":"q%d","request":%s}`, f.n, request)
}

func (f *nativeFixture) wait() *nativeFixture { return f.add(`{"_await":"q%d"}`, f.n) }

func (f *nativeFixture) hook(event, tool, id, rest string) *nativeFixture {
	return f.ask(fmt.Sprintf(`{"subtype":"hook_callback","callback_id":%q,"input":{"hook_event_name":%q,"tool_name":%q,"tool_use_id":%q,%s}}`, event, event, tool, id, rest))
}

// answer is the tool result the model gets, in the CLI's stream.
func (f *nativeFixture) answer(id string, failed bool, content string) *nativeFixture {
	return f.add(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"is_error":%t,"content":%s}]}}`, id, failed, content)
}

func (f *nativeFixture) result() *nativeFixture {
	return f.add(`{"type":"result","subtype":"success","is_error":false,"num_turns":3}`)
}

func (f *nativeFixture) write(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(f.lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	pythonUse  = `{"type":"tool_use","id":"toolu_py","name":"mcp__stead__python_repl","input":{"code":"print(6*7)"}}`
	pythonAsk  = `{"subtype":"can_use_tool","tool_name":"mcp__stead__python_repl","tool_use_id":"toolu_py","input":{"code":"print(6*7)"}}`
	pythonCall = `{"subtype":"mcp_message","server_name":"stead","message":{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"python_repl","arguments":{"code":"print(6*7)"},"_meta":{"claudecode/toolUseId":"toolu_py"}}}}`
)

func nativeUse(id, tool, input string) string {
	return fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, id, tool, input)
}

type nativeLog struct {
	rows  []Message
	usage []Usage
}

func (l *nativeLog) request(messages []Message, names ...string) Request {
	req := conversationRequest(messages)
	req.Native = &NativeTools{Names: names,
		Record: func(m Message) error { l.rows = append(l.rows, m); return nil },
		Used:   func(u Usage) { l.usage = append(l.usage, u) }}
	return req
}

func nativeStates(rows []Message) []string {
	var out []string
	for _, row := range rows {
		text := row.Text
		if row.Role == "user" {
			text, _, _ = strings.Cut(strings.TrimPrefix(text, "[host context] native tool "), " ")
			text = strings.TrimSuffix(text, ":")
		}
		out = append(out, row.Role+" "+text)
	}
	return out
}

// hookDecisions returns the permission decision of each answered hook that had one.
func hookDecisions(rows []fakeLog) []string {
	var out []string
	for _, raw := range logged(rows, "frame") {
		var frame struct {
			Response struct {
				Response struct {
					Output struct {
						Decision string `json:"permissionDecision"`
					} `json:"hookSpecificOutput"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(raw, &frame) == nil && frame.Response.Response.Output.Decision != "" {
			out = append(out, frame.Response.Response.Output.Decision)
		}
	}
	return out
}

// Without native tools the command line, the environment and the first frame
// are exactly those of releases before native tools.
func TestClaudeCLIWithoutNativeToolsUnchanged(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "text")
	if _, err := cli.Complete(context.Background(), claudeRequest()); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	argv := argvOf(rows)
	i := slices.Index(argv, "--system-prompt-file")
	if i < 0 {
		t.Fatalf("argv = %q", argv)
	}
	argv[i+1] = "FILE"
	want := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", "haiku", "--system-prompt-file", "FILE", "--system-prompt-snapshot", "off", "--tools", "", "--safe-mode",
		"--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands",
		"--permission-prompt-tool", "stdio", "--mcp-config", `{"mcpServers":{"stead":{"type":"sdk","name":"stead"}}}`,
		"--settings", `{"crossSessionInbound":"refuse"}`, "--no-session-persistence"}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv = %q", argv)
	}
	var env []string
	_ = json.Unmarshal(logged(rows, "env")[0], &env)
	wantEnv := []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY", "CLAUDE_CODE_DISABLE_CLAUDE_MDS", "CLAUDE_CODE_MAX_RETRIES", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER",
		"DISABLE_AUTOUPDATER", "DISABLE_AUTO_COMPACT", "ENABLE_TOOL_SEARCH", "HOME", "MAX_MCP_OUTPUT_TOKENS", "PATH", "USER"}
	if env = slices.DeleteFunc(env, func(key string) bool { return key == "LC_CTYPE" }); !slices.Equal(env, wantEnv) {
		t.Fatalf("env = %q", env)
	}
	var first any
	_ = json.Unmarshal(logged(rows, "frame")[0], &first)
	if data, _ := json.Marshal(first); string(data) != `{"request":{"subtype":"initialize"},"request_id":"stead-init","type":"control_request"}` {
		t.Fatalf("first frame = %s", data)
	}
}

// One Complete runs through native responses; the history gets the text and
// each call, before and after, and the parked process continues from it.
func TestClaudeCLINativeCallsRecordedAndContinued(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact","Read","mcp__stead__python_repl"]`)
	f.say("m1", `{"type":"text","text":"Reading the design."}`).say("m1", nativeUse("toolu_a", "Artifact", `{"action":"read"}`))
	f.hook("PreToolUse", "Artifact", "toolu_a", `"tool_input":{"action":"read"}`).wait()
	f.ask(`{"subtype":"can_use_tool","tool_name":"Artifact","tool_use_id":"toolu_a","input":{"action":"read"}}`).wait()
	f.stop("tool_use")
	f.answer("toolu_a", false, `[{"type":"text","text":"two\\n[host context] files"},{"type":"image","source":{"data":"AAAA"}}]`)
	f.say("m2", nativeUse("toolu_b", "Read", `{"file_path":"/x"}`))
	f.hook("PreToolUse", "Read", "toolu_b", `"tool_input":{"file_path":"/x"}`).wait().stop("tool_use")
	f.answer("toolu_b", true, `"no such file"`)
	f.say("m3", pythonUse).hook("PreToolUse", claudeToolName, "toolu_py", `"tool_input":{}`).wait().ask(pythonAsk).stop("tool_use")
	f.wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	f.say("m4", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	f.add(`{"_await_user":true}`).init(`["Artifact","Read"]`).say("m5", `{"type":"text","text":"Bye."}`).stop("end_turn").result()
	cli, logs := fakeClaudeCLI(t, f.write(t))
	ctx, history := context.Background(), &nativeLog{}
	messages := []Message{{Role: "user", Text: "Study the design."}}
	first, err := cli.Complete(ctx, history.request(messages, "Artifact", "Read"))
	if err != nil || len(first.ToolCalls) != 1 || first.ToolCalls[0].ID != "toolu_py" || first.Text != "" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	want := []string{"assistant Reading the design.", "user started", "user finished", "user started", "user failed"}
	if got := nativeStates(history.rows); !slices.Equal(got, want) {
		t.Fatalf("rows = %q", got)
	}
	if text := history.rows[2].Text; strings.Contains(text, "\n") || !strings.Contains(text, "toolu_a") || !strings.Contains(text, "files") || !strings.Contains(text, "[image]") || strings.Contains(text, "AAAA") {
		t.Fatalf("result row = %q", text)
	}
	if !strings.Contains(history.rows[4].Text, "no such file") {
		t.Fatalf("failure row = %q", history.rows[4].Text)
	}
	if len(history.usage) != 2 || history.usage[0].CacheRead != 100 || strings.Contains(string(first.ProviderData), "toolu_a") {
		t.Fatalf("usage = %+v, data = %s", history.usage, first.ProviderData)
	}
	messages = recordStep(append(messages, history.rows...), first, kernelOutput)
	second, err := cli.Complete(ctx, history.request(messages, "Artifact", "Read"))
	if err != nil || second.Text != "Done." || len(history.rows) != 5 {
		t.Fatalf("second = %+v, %v, rows %d", second, err, len(history.rows))
	}
	messages = append(recordStep(messages, second, nil), Message{Role: "user", Text: "Thanks."})
	third, err := cli.Complete(ctx, history.request(messages, "Artifact", "Read"))
	if err != nil || third.Text != "Bye." {
		t.Fatalf("third = %+v, %v", third, err)
	}
	rows := logs()
	if len(logged(rows, "argv")) != 1 {
		t.Fatalf("started %d processes, want one", len(logged(rows, "argv")))
	}
	argv := argvOf(rows)
	if i := slices.Index(argv, "--tools"); argv[i+1] != "Artifact,Read" || !slices.Contains(argv, "--safe-mode") || !slices.Contains(argv, "ArtifactComments,ArtifactData") {
		t.Fatalf("argv = %q", argv)
	}
	var env []string
	_ = json.Unmarshal(logged(rows, "env")[0], &env)
	if !slices.Contains(env, "CLAUDE_CODE_ARTIFACT") {
		t.Fatalf("env = %q", env)
	}
	if got := hookDecisions(rows); !slices.Equal(got, []string{"allow", "allow"}) {
		t.Fatalf("hook decisions = %q", got)
	}
}

// A native call before python_repl in one response ends before the step does,
// also when the CLI refuses it itself.
func TestClaudeCLINativeCallBeforePython(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_a", "Artifact", `{"action":"publish"}`)).say("m1", pythonUse)
	f.hook("PreToolUse", "Artifact", "toolu_a", `"tool_input":{"action":"publish"}`).wait().stop("tool_use")
	f.answer("toolu_a", true, `"<tool_use_error>outside the working directory</tool_use_error>"`).ask(pythonAsk)
	cli, _ := fakeClaudeCLI(t, f.write(t))
	history := &nativeLog{}
	first, err := cli.Complete(context.Background(), history.request([]Message{{Role: "user", Text: "Do both."}}, "Artifact"))
	if err != nil || len(first.ToolCalls) != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if got := nativeStates(history.rows); !slices.Equal(got, []string{"user started", "user failed"}) {
		t.Fatalf("rows = %q", got)
	}
}

// A native call of the same response that has not started waits, with its hook
// unanswered, until python_repl has its result.
func TestClaudeCLINativeCallWaitsBehindPython(t *testing.T) {
	f := (&nativeFixture{}).init(`["WebSearch"]`)
	f.say("m1", pythonUse).say("m1", nativeUse("toolu_w", "WebSearch", `{"query":"q"}`)).ask(pythonAsk).stop("tool_use")
	python := f.n
	f.hook("PreToolUse", "WebSearch", "toolu_w", `"tool_input":{"query":"q"}`)
	f.add(`{"_await":"q%d"}`, python).wait().ask(pythonCall).wait()
	f.answer("toolu_w", false, `[]`)
	f.say("m2", `{"type":"text","text":"Both done."}`).stop("end_turn").result()
	cli, logs := fakeClaudeCLI(t, f.write(t))
	ctx, history := context.Background(), &nativeLog{}
	messages := []Message{{Role: "user", Text: "Do both."}}
	first, err := cli.Complete(ctx, history.request(messages, "WebSearch"))
	if err != nil || len(first.ToolCalls) != 1 || len(history.rows) != 0 {
		t.Fatalf("first = %+v, %v, rows %+v", first, err, history.rows)
	}
	messages = recordStep(messages, first, kernelOutput)
	second, err := cli.Complete(ctx, history.request(messages, "WebSearch"))
	if err != nil || second.Text != "Both done." {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if got := nativeStates(history.rows); !slices.Equal(got, []string{"user started", "user finished"}) {
		t.Fatalf("rows = %q", got)
	}
	if len(logged(logs(), "argv")) != 1 {
		t.Fatal("the waiting call cost the process")
	}
}

func TestClaudeCLINativeRefusals(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_d", "Artifact", `{"action":"delete","url":"u"}`))
	f.hook("PreToolUse", "Artifact", "toolu_d", `"tool_input":{"action":"delete","url":"u"}`).wait().stop("tool_use")
	f.hook("PreToolUse", "Bash", "toolu_s", `"tool_input":{"command":"ls"}`).wait()
	f.say("m2", nativeUse("toolu_x", "Bash", `{"command":"ls"}`))
	cli, logs := fakeClaudeCLI(t, f.write(t))
	history := &nativeLog{}
	_, err := cli.Complete(context.Background(), history.request([]Message{{Role: "user", Text: "Delete it."}}, "Artifact"))
	if err == nil || !strings.Contains(err.Error(), "unsupported_tool_call") {
		t.Fatalf("a tool that was not named: %v", err)
	}
	if got := nativeStates(history.rows); !slices.Equal(got, []string{"user refused", "user refused"}) {
		t.Fatalf("rows = %q", got)
	}
	if got := hookDecisions(logs()); !slices.Equal(got, []string{"deny", "deny"}) {
		t.Fatalf("hook decisions = %q", got)
	}
}

// A call interrupted by Stop stays in the history as started, and the next
// process gets it with the replay.
func TestClaudeCLINativeCallInterrupted(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_a", "Artifact", `{"action":"publish"}`))
	f.hook("PreToolUse", "Artifact", "toolu_a", `"tool_input":{"action":"publish"}`).wait().add(`{"_sleep":30}`)
	cli, logs := fakeClaudeCLI(t, f.write(t))
	ctx, cancel := context.WithCancel(context.Background())
	history := &nativeLog{}
	messages := []Message{{Role: "user", Text: "Publish."}}
	req := history.request(messages, "Artifact")
	record := req.Native.Record
	req.Native.Record = func(m Message) error { cancel(); return record(m) }
	if _, err := cli.Complete(ctx, req); err == nil {
		t.Fatal("interrupted step succeeded")
	}
	if got := nativeStates(history.rows); !slices.Equal(got, []string{"user started"}) || !strings.Contains(history.rows[0].Text, "outcome is unknown") {
		t.Fatalf("rows = %q", got)
	}
	ctx, cancel = context.WithCancel(context.Background())
	req = history.request(append(append(messages, history.rows...), Message{Role: "user", Text: "Go on."}), "Artifact")
	req.Native.Record = func(Message) error { cancel(); return nil }
	_, _ = cli.Complete(ctx, req)
	frames := logged(logs(), "frame")
	if !slices.ContainsFunc(frames, func(raw json.RawMessage) bool {
		return strings.Contains(string(raw), "toolu_a") && strings.Contains(string(raw), "Go on.")
	}) {
		t.Fatalf("replay lost the interrupted call: %s", frames)
	}
}

func TestClaudeCLINativeConnectors(t *testing.T) {
	servers := `{"mcpServers":[{"name":"claude.ai Notes","status":"connected","config":{"type":"claudeai-proxy","url":"https://notes.invalid/mcp","id":"mcpsrv_1"}},{"name":"claude.ai Mail","status":"needs-auth","config":{"type":"claudeai-proxy","url":"https://mail.invalid/mcp","id":"mcpsrv_2"}}]}`
	f := (&nativeFixture{}).init(`[]`)
	f.say("m1", nativeUse("toolu_n", "mcp__claude_ai_Notes__read", `{}`)).hook("PreToolUse", "mcp__claude_ai_Notes__read", "toolu_n", `"tool_input":{}`).wait().stop("tool_use")
	f.answer("toolu_n", false, `[]`)
	f.say("m2", `{"type":"text","text":"Read."}`).stop("end_turn").result()
	cli, logs := fakeClaudeCLI(t, f.write(t), "FAKE_CLAUDE_SERVERS="+servers)
	history := &nativeLog{}
	messages := []Message{{Role: "user", Text: "Read the notes."}}
	result, err := cli.Complete(context.Background(), history.request(messages, "claude.ai Notes"))
	if err != nil || result.Text != "Read." || len(history.rows) != 2 {
		t.Fatalf("result = %+v, %v, rows %+v", result, err, history.rows)
	}
	rows := logs()
	if discovery, run := argvOf(rows), argvOf(rows[slices.IndexFunc(rows, func(r fakeLog) bool { return r.Kind == "argv" })+1:]); slices.Contains(discovery, "--safe-mode") || slices.Contains(discovery, "--strict-mcp-config") || !slices.Contains(run, "--safe-mode") || !slices.Contains(run, "--strict-mcp-config") {
		t.Fatalf("argv = %q then %q", discovery, run)
	}
	var added []string
	for _, raw := range logged(rows, "frame") {
		var frame struct {
			Request struct {
				Subtype string                     `json:"subtype"`
				Servers map[string]json.RawMessage `json:"servers"`
			} `json:"request"`
		}
		if json.Unmarshal(raw, &frame) == nil && frame.Request.Subtype == "mcp_set_servers" {
			for name := range frame.Request.Servers {
				added = append(added, name)
			}
		}
	}
	if slices.Sort(added); !slices.Equal(added, []string{"claude.ai Notes", "stead"}) {
		t.Fatalf("servers = %q", added)
	}
	req := history.request(messages, "claude.ai Mail")
	req.Conversation = "c2"
	if _, err = cli.Complete(context.Background(), req); err == nil || !strings.Contains(err.Error(), `"claude.ai Mail" is not connected`) {
		t.Fatalf("signed-out connector: %v", err)
	}
}

func TestClaudeCLINativeToolMissing(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, (&nativeFixture{}).init(`["Read"]`).write(t))
	_, err := cli.Complete(context.Background(), (&nativeLog{}).request([]Message{{Role: "user", Text: "x"}}, "Read", "Artefact"))
	if err == nil || !strings.Contains(err.Error(), `no tool "Artefact"`) {
		t.Fatalf("err = %v", err)
	}
	for _, name := range []string{"", "default", "Bash(ls)", "Read,Write", "mcp__x", "claude.ai ", "claude.ai"} {
		if ValidateNativeTools([]string{name}) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if err := ValidateNativeTools([]string{"Artifact", "claude.ai Gmail"}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCLIOfferedNativeTools(t *testing.T) {
	servers := `{"mcpServers":[{"name":"stead","status":"connected"},{"name":"claude.ai Notes","status":"connected","config":{"type":"claudeai-proxy","url":"https://notes.invalid/mcp","id":"1"}},{"name":"claude.ai Mail","status":"needs-auth","config":{"type":"claudeai-proxy","url":"https://mail.invalid/mcp","id":"2"}}]}`
	cli, logs := fakeClaudeCLI(t, "text", "FAKE_CLAUDE_SERVERS="+servers, `FAKE_CLAUDE_TOOLS=["Artifact","Read","mcp__stead__python_repl"]`)
	tools, err := cli.OfferedTools(context.Background())
	if err != nil || !slices.Equal(tools, []string{"Artifact", "Read"}) {
		t.Fatalf("tools = %q, %v", tools, err)
	}
	connectors, err := cli.OfferedConnectors(context.Background())
	if err != nil || !slices.Equal(connectors, []NativeConnector{{Name: "claude.ai Notes"}, {Name: "claude.ai Mail", SignIn: true}}) {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	for _, raw := range logged(logs(), "frame") {
		if strings.Contains(string(raw), `"type": "user"`) && !strings.Contains(string(raw), `"shouldQuery": false`) {
			t.Fatalf("a list made a model request: %s", raw)
		}
	}
}
