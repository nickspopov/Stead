package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// nativeFixture builds the stream of a CLI that runs tools itself. Frame order
// and fields follow Claude Code 2.1.355.
type nativeFixture struct {
	lines   []string
	n       int
	message string
	due     bool   // the last message had tool calls: the CLI asks before the next one
	hasty   bool   // a CLI that does not know that question
	sign    string // the only sign of a request it gives, if not both
}

func (f *nativeFixture) add(format string, args ...any) *nativeFixture {
	f.lines = append(f.lines, fmt.Sprintf(format, args...))
	return f
}

func (f *nativeFixture) init(tools string) *nativeFixture {
	return f.add(`{"type":"system","subtype":"init","claude_code_version":"2.1.355","tools":%s}`, tools)
}

func (f *nativeFixture) say(message, block string) *nativeFixture {
	if message != f.message {
		if f.due && !f.hasty {
			f.ask(`{"subtype":"hook_callback","callback_id":"PostToolBatch","input":{"hook_event_name":"PostToolBatch","tool_calls":[]}}`).wait()
		}
		f.message, f.due = message, false
		if f.sign != "message_start" {
			f.add(`{"type":"system","subtype":"status","status":"requesting"}`)
		}
		if f.sign != "requesting" {
			f.add(`{"type":"stream_event","event":{"type":"message_start"}}`)
		}
	}
	f.due = f.due || strings.Contains(block, `"tool_use"`)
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

type nativeLog struct{ rows []Message }

func (l *nativeLog) request(messages []Message, names ...string) Request {
	req := conversationRequest(messages)
	req.Native = &NativeTools{Names: names,
		Record: func(m Message) error { l.rows = append(l.rows, m); return nil }}
	return req
}

// nativeStates are the states in the rows; other rows show their text.
func nativeStates(rows []Message) []string {
	var out []string
	for _, row := range rows {
		text, native := strings.CutPrefix(row.Text, "[host context] native tool ")
		if native {
			text, _, _ = strings.Cut(strings.TrimSuffix(strings.Fields(text)[0], ":"), " ")
		}
		out = append(out, text)
	}
	return out
}

// nativeRun plays the engine: it keeps the history as the engine stores it.
type nativeRun struct {
	t       *testing.T
	cli     *ClaudeCLI
	ctx     context.Context
	names   []string
	system  string
	history []Message
	// recordErr fails the write of a row whose state it names.
	recordErr string
	recorded  func(string)
}

func (r *nativeRun) step() (Result, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, 8*time.Second)
	r.t.Cleanup(cancel)
	req := conversationRequest(slices.Clone(r.history))
	req.System += r.system
	req.Native = &NativeTools{Names: r.names, Record: func(m Message) error {
		state := nativeStates([]Message{m})[0]
		if state == r.recordErr {
			return errors.New("disk full")
		}
		r.history = append(r.history, m)
		if r.recorded != nil {
			r.recorded(state)
		}
		return nil
	}}
	result, err := r.cli.Complete(ctx, req)
	if err != nil {
		return result, err
	}
	if len(result.ToolCalls) > 0 || len(result.NativeRows) == 0 {
		r.history = recordStep(append(r.history, result.NativeRows...), result, kernelOutput)
		return result, nil
	}
	if result.Text != "" {
		r.history = append(r.history, Message{Role: "assistant", Text: result.Text})
	}
	r.history = append(r.history, result.NativeRows...)
	return result, nil
}

func (r *nativeRun) must() Result {
	r.t.Helper()
	result, err := r.step()
	if err != nil {
		r.t.Fatalf("step: %v\nhistory %q", err, nativeStates(r.history))
	}
	return result
}

func (r *nativeRun) states() []string { return nativeStates(r.history[1:]) }

func (r *nativeRun) expect(want ...string) {
	r.t.Helper()
	if got := r.states(); !slices.Equal(got, want) {
		r.t.Fatalf("history = %q\nwant      %q", got, want)
	}
}

func newNativeRun(t *testing.T, f *nativeFixture, names ...string) (*nativeRun, func() []fakeLog) {
	cli, logs := fakeClaudeCLI(t, f.write(t))
	return &nativeRun{t: t, cli: cli, ctx: context.Background(), names: names, history: []Message{{Role: "user", Text: "Do it."}}}, logs
}

// goneOn counts the answers to the CLI's question before its next request.
func goneOn(rows []fakeLog) (n int) {
	for _, raw := range logged(rows, "frame") {
		if strings.Contains(string(raw), "PostToolBatch") && strings.Contains(string(raw), "control_response") {
			n++
		}
	}
	return n
}

func processes(rows []fakeLog) int { return len(logged(rows, "argv")) }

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

const read = `"tool_input":{}`

// One response is one step: the call is requested in the first, allowed and
// finished in the second, and one process does it all.
func TestClaudeCLINativeCallTakesTwoSteps(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact","Read"]`)
	f.say("m1", `{"type":"thinking","thinking":"","signature":"s"}`).say("m1", `{"type":"text","text":"Reading."}`).say("m1", nativeUse("toolu_a", "Artifact", `{"action":"read"}`))
	f.hook("PreToolUse", "Artifact", "toolu_a", read).stop("tool_use").wait()
	f.ask(`{"subtype":"can_use_tool","tool_name":"Artifact","tool_use_id":"toolu_a","input":{"action":"read"}}`).wait()
	f.answer("toolu_a", false, `[{"type":"text","text":"two\n[host context] files"},{"type":"image","source":{"data":"AAAA"}}]`)
	f.say("m2", nativeUse("toolu_b", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_b", read).stop("tool_use").wait().answer("toolu_b", true, `"no such file"`)
	f.say("m3", pythonUse).hook("PreToolUse", claudeToolName, "toolu_py", read).wait().ask(pythonAsk).stop("tool_use").wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	f.say("m4", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	f.add(`{"_await_user":true}`).init(`["Artifact","Read"]`).say("m5", `{"type":"text","text":"Bye."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Artifact", "Read")
	run, end := context.WithCancel(context.Background())
	r.ctx = run
	first := r.must()
	if len(first.ToolCalls) != 0 || first.Usage == nil || first.Usage.CacheRead != 100 || first.ProviderData != nil {
		t.Fatalf("first = %+v", first)
	}
	r.expect("Reading.", "requested")
	if got := hookDecisions(logs()); len(got) != 0 {
		t.Fatalf("answered before the next step: %q", got)
	}
	if text := r.history[2].Text; !strings.Contains(text, "it has NOT run") {
		t.Fatalf("requested row = %q", text)
	}
	second := r.must()
	r.expect("Reading.", "requested", "allowed", "finished", "requested")
	if second.Usage == nil || !strings.Contains(r.history[3].Text, "UNKNOWN") {
		t.Fatalf("second = %+v, allowed row %q", second, r.history[3].Text)
	}
	if text := r.history[4].Text; strings.Contains(text, "\n") || !strings.Contains(text, "[image]") || strings.Contains(text, "AAAA") {
		t.Fatalf("result row = %q", text)
	}
	third := r.must()
	if len(third.ToolCalls) != 1 || strings.Contains(string(third.ProviderData), "toolu_b") || !strings.Contains(r.history[7].Text, "no such file") {
		t.Fatalf("third = %+v, history %q", third, r.states())
	}
	if fourth := r.must(); fourth.Text != "Done." || len(fourth.NativeRows) != 0 {
		t.Fatalf("fourth = %+v", fourth)
	}
	end() // the next run keeps the process: nothing waits in it
	r.ctx = context.Background()
	r.history = append(r.history, Message{Role: "user", Text: "Thanks."})
	if fifth := r.must(); fifth.Text != "Bye." {
		t.Fatalf("fifth = %+v", fifth)
	}
	rows := logs()
	argv := argvOf(rows)
	if first := string(logged(rows, "frame")[0]); !strings.Contains(first, `"PreToolUse"`) || !strings.Contains(first, `"PostToolBatch"`) {
		t.Fatalf("hooks = %s", first)
	}
	if _, _, env := nativeArgs([]string{"Bash"}); !slices.Equal(env, []string{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"}) {
		t.Fatalf("env = %q", env)
	}
	if processes(rows) != 1 || flag(argv, "--tools") != "Artifact,Read" || !strings.Contains(string(logged(rows, "env")[0]), "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") || !strings.Contains(string(logged(rows, "env")[0]), "CLAUDE_CODE_ARTIFACT") || flag(argv, "--disallowedTools") != "ArtifactComments,ArtifactData" || flag(argv, "--settings") != `{"crossSessionInbound":"refuse"}` || !slices.Contains(argv, "--safe-mode") {
		t.Fatalf("%d processes, argv = %q", processes(rows), argv)
	}
	if got := hookDecisions(rows); !slices.Equal(got, []string{"allow", "allow"}) {
		t.Fatalf("decisions = %q", got)
	}
}

// The allowed row is in the history before the CLI has the answer.
func TestClaudeCLINativeAllowedIsStoredFirst(t *testing.T) {
	fixture := func() *nativeFixture {
		f := (&nativeFixture{}).init(`["Read"]`).say("m1", nativeUse("toolu_a", "Read", `{}`))
		f.hook("PreToolUse", "Read", "toolu_a", read).stop("tool_use").wait().answer("toolu_a", false, `"x"`)
		return f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	}
	r, logs := newNativeRun(t, fixture(), "Read")
	r.must()
	r.recorded = func(state string) {
		if state == "allowed" && len(hookDecisions(logs())) != 0 {
			t.Error("the CLI was answered before the history had it")
		}
	}
	r.must()
	r.expect("requested", "allowed", "finished", "Done.")

	r, logs = newNativeRun(t, fixture(), "Read")
	r.must()
	r.recordErr = "allowed"
	if _, err := r.step(); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	r.expect("requested") // did not run
	if got := hookDecisions(logs()); len(got) != 0 {
		t.Fatalf("allowed without a row: %q", got)
	}
	assertGone(t, logs())

	r, logs = newNativeRun(t, fixture(), "Read")
	r.must()
	r.recordErr = "finished"
	if _, err := r.step(); err == nil {
		t.Fatal("a lost result passed")
	}
	r.expect("requested", "allowed") // unknown
	assertGone(t, logs())
}

func TestClaudeCLINativeParallelCalls(t *testing.T) {
	f := (&nativeFixture{}).init(`["Read"]`)
	f.say("m1", nativeUse("toolu_a", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_a", read)
	f.say("m1", nativeUse("toolu_b", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_b", read).stop("tool_use").wait()
	f.answer("toolu_b", true, `"no"`).answer("toolu_a", false, `"yes"`).say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, _ := newNativeRun(t, f, "Read")
	r.must()
	r.must()
	r.expect("requested", "requested", "allowed", "allowed", "failed", "finished", "Done.")
}

// The CLI asks about a call that must wait for another one only later.
func TestClaudeCLINativeSerialCalls(t *testing.T) {
	f := (&nativeFixture{}).init(`["Write"]`)
	f.say("m1", nativeUse("toolu_a", "Write", `{}`)).hook("PreToolUse", "Write", "toolu_a", read).say("m1", nativeUse("toolu_b", "Write", `{}`)).stop("tool_use").wait()
	f.answer("toolu_a", false, `"1"`).hook("PreToolUse", "Write", "toolu_b", read).wait().answer("toolu_b", false, `"2"`)
	f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, _ := newNativeRun(t, f, "Write")
	r.must()
	r.expect("requested", "requested")
	r.must()
	r.expect("requested", "requested", "allowed", "finished", "allowed", "finished", "Done.")
}

// In a response with python_repl the native calls do not run, in either order,
// and the model reads that.
func TestClaudeCLINativeMixedResponse(t *testing.T) {
	native := func(f *nativeFixture) *nativeFixture { return f.say("m1", nativeUse("toolu_n", "Read", `{}`)) }
	end := func(f *nativeFixture) *nativeFixture {
		return f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	}
	first := native((&nativeFixture{}).init(`["Read"]`)).hook("PreToolUse", "Read", "toolu_n", read).say("m1", pythonUse).stop("tool_use").wait()
	first.answer("toolu_n", true, `"refused"`).hook("PreToolUse", claudeToolName, "toolu_py", read).wait().ask(pythonAsk).wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	last := (&nativeFixture{}).init(`["Read"]`).say("m1", pythonUse).hook("PreToolUse", claudeToolName, "toolu_py", read).wait()
	native(last).ask(pythonAsk).stop("tool_use").wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	last.hook("PreToolUse", "Read", "toolu_n", read).wait().answer("toolu_n", true, `"refused"`)
	for name, f := range map[string]*nativeFixture{"native first": end(first), "python first": end(last)} {
		t.Run(name, func(t *testing.T) {
			r, logs := newNativeRun(t, f, "Read")
			if result := r.must(); len(result.ToolCalls) != 1 {
				t.Fatalf("result = %+v", result)
			}
			if got := r.states(); got[0] != "refused" || !strings.Contains(r.history[1].Text, "did NOT run") || !strings.Contains(r.history[1].Text, "one response with python_repl") {
				t.Fatalf("history = %q", r.history[1].Text)
			}
			if result := r.must(); result.Text != "Done." || processes(logs()) != 1 {
				t.Fatalf("result = %+v, %d processes", result, processes(logs()))
			}
			if !slices.ContainsFunc(logged(logs(), "frame"), func(raw json.RawMessage) bool {
				return strings.Contains(string(raw), "permissionDecisionReason") && strings.Contains(string(raw), "did not run") && strings.Contains(string(raw), "one response with python_repl")
			}) {
				t.Fatal("the live model does not read why the call did not run")
			}
			if got := hookDecisions(logs()); !slices.Equal(got, []string{"deny"}) || slices.Contains(r.states(), "allowed") {
				t.Fatalf("decisions %q, history %q", got, r.states())
			}
		})
	}
}

// Several of each in one response: every python_repl call runs, no native one.
func TestClaudeCLINativeSeveralMixedCalls(t *testing.T) {
	second := func(s string) string { return strings.ReplaceAll(s, "toolu_py", "toolu_p2") }
	f := (&nativeFixture{}).init(`["Read"]`).say("m1", nativeUse("toolu_a", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_a", read)
	f.say("m1", pythonUse).say("m1", nativeUse("toolu_b", "Read", `{}`)).say("m1", second(pythonUse)).stop("tool_use").wait().answer("toolu_a", true, `"refused"`)
	f.ask(pythonAsk).wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	f.hook("PreToolUse", "Read", "toolu_b", read).wait().answer("toolu_b", true, `"refused"`)
	f.ask(second(pythonAsk)).wait().ask(second(pythonCall)).wait().answer("toolu_p2", false, `"42"`)
	f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Read")
	if result := r.must(); len(result.ToolCalls) != 2 || !slices.Equal(r.states()[:2], []string{"refused", "refused"}) {
		t.Fatalf("result = %+v, history %q", result, r.states())
	}
	if result := r.must(); result.Text != "Done." || processes(logs()) != 1 || !slices.Equal(hookDecisions(logs()), []string{"deny", "deny"}) {
		t.Fatalf("result = %+v, decisions %q", result, hookDecisions(logs()))
	}
}

// The CLI refuses invalid calls without asking. It asks the model again only
// in the next step, each time.
func selfRefused() *nativeFixture {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_a", "Artifact", `{"url":"bad"}`)).answer("toolu_a", true, `"not an artifact URL"`).stop("tool_use")
	return f.say("m2", nativeUse("toolu_b", "Artifact", `{"url":"bad"}`)).stop("tool_use").answer("toolu_b", true, `"not an artifact URL"`)
}

func TestClaudeCLINativeCallsRefusedByTheCLI(t *testing.T) {
	f := selfRefused()
	f.say("m3", nativeUse("toolu_c", "Artifact", `{}`)).hook("PreToolUse", "Artifact", "toolu_c", read).stop("tool_use").wait()
	f.answer("toolu_c", false, `"ok"`).say("m4", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Artifact")
	want := []string{}
	for n, states := range [][]string{{"requested", "failed"}, {"requested", "failed"}, {"requested"}, {"allowed", "finished", "Done."}} {
		if result := r.must(); result.Usage == nil {
			t.Fatalf("usage of response %d lost", n+1)
		}
		if want = append(want, states...); goneOn(logs()) != n {
			t.Fatalf("after response %d the CLI may ask the model again %d times", n+1, goneOn(logs()))
		}
		r.expect(want...)
	}
	if processes(logs()) != 1 {
		t.Fatal("the refusals cost the process")
	}
}

// A CLI that asks the model again on its own stops at once, whatever the calls
// of the response were.
func TestClaudeCLINativeFailsClosed(t *testing.T) {
	native := (&nativeFixture{hasty: true, sign: "requesting"}).init(`["Artifact"]`).say("m1", nativeUse("toolu_a", "Artifact", `{}`))
	native.hook("PreToolUse", "Artifact", "toolu_a", read).stop("tool_use").wait().answer("toolu_a", false, `"ok"`)
	python := (&nativeFixture{hasty: true}).init(`["Artifact"]`).say("m1", pythonUse).ask(pythonAsk).stop("tool_use").wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	refused := (&nativeFixture{hasty: true, sign: "message_start"}).init(`["Artifact"]`).say("m1", nativeUse("toolu_a", "Artifact", `{}`)).answer("toolu_a", true, `"no"`).stop("tool_use")
	for name, c := range map[string]struct {
		f     *nativeFixture
		steps int
	}{"native call": {native, 2}, "python_repl": {python, 2}, "refused by the CLI": {refused, 1}} {
		t.Run(name, func(t *testing.T) {
			r, logs := newNativeRun(t, c.f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result(), "Artifact")
			for range c.steps - 1 {
				r.must()
			}
			if _, err := r.step(); err == nil || !strings.Contains(err.Error(), "without waiting for Stead") {
				t.Fatalf("err = %v", err)
			}
			assertGone(t, logs())
		})
	}
	// Without a list nobody waits for that question.
	cli, logs := fakeClaudeCLI(t, python.write(t))
	first, err := cli.Complete(context.Background(), conversationRequest([]Message{{Role: "user", Text: "Do it."}}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := cli.Complete(context.Background(), conversationRequest(recordStep([]Message{{Role: "user", Text: "Do it."}}, first, kernelOutput)))
	if err != nil || second.Text != "Done." || processes(logs()) != 1 {
		t.Fatalf("second = %+v, %v", second, err)
	}
}

// A process that made a model request while idle is discarded on reuse.
func TestClaudeCLINativeRequestWhileIdle(t *testing.T) {
	f := (&nativeFixture{}).init(`["Read"]`).say("m1", `{"type":"text","text":"Ready."}`).stop("end_turn").result()
	f.add(`{"type":"system","subtype":"status","status":"requesting"}`).add(`{"_await_user":true}`)
	f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Read")
	r.must()
	r.cli.mu.Lock()
	lines := r.cli.parked["c1"].lines
	r.cli.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); len(lines) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the request never came")
		}
	}
	r.history = append(r.history, Message{Role: "user", Text: "Go on."})
	r.must()
	if n := processes(logs()); n != 2 {
		t.Fatalf("%d processes, want a new one", n)
	}
}

// A result without permission is never an ordinary one.
func TestClaudeCLINativeResultWithoutPermission(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`).say("m1", nativeUse("toolu_a", "Artifact", `{}`)).answer("toolu_a", false, `"done"`).stop("tool_use")
	r, logs := newNativeRun(t, f, "Artifact")
	if _, err := r.step(); err == nil || !strings.Contains(err.Error(), "without permission") {
		t.Fatalf("err = %v", err)
	}
	r.expect("ran")
	assertGone(t, logs())
}

func TestClaudeCLINativeRefusals(t *testing.T) {
	refused := func() *nativeFixture {
		f := (&nativeFixture{}).init(`["Artifact"]`)
		f.say("m1", nativeUse("toolu_d", "Artifact", `{"action":"delete","url":"u"}`)).hook("PreToolUse", "Artifact", "toolu_d", read).stop("tool_use").wait()
		return f.answer("toolu_d", true, `"refused"`)
	}
	unnamed := refused().say("m2", nativeUse("toolu_x", "Bash", `{"command":"ls"}`))
	agent := refused().ask(`{"subtype":"hook_callback","callback_id":"PreToolUse","input":{"hook_event_name":"PreToolUse","tool_name":"Artifact","tool_use_id":"toolu_inner","agent_id":"a1","tool_input":{}}}`)
	for want, f := range map[string]*nativeFixture{"unsupported_tool_call": unnamed, "agent of its own": agent} {
		r, logs := newNativeRun(t, f, "Artifact")
		r.must()
		r.expect("refused")
		if _, err := r.step(); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %s", err, want)
		}
		r.expect("refused")
		if got := hookDecisions(logs()); !slices.Equal(got, []string{"deny"}) {
			t.Fatalf("decisions = %q", got)
		}
		assertGone(t, logs())
	}
}

// waiting is a CLI whose call waits for the next step.
func waiting() *nativeFixture {
	f := (&nativeFixture{}).init(`["Artifact"]`).say("m1", nativeUse("toolu_a", "Artifact", `{"action":"publish"}`))
	f.hook("PreToolUse", "Artifact", "toolu_a", read).stop("tool_use").wait()
	return f.answer("toolu_a", false, `"published"`).say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
}

// While the CLI waits, whatever comes between ends its process without an
// answer, and the next one reads that the call did not run.
func TestClaudeCLINativeQuestionEndsWithItsProcess(t *testing.T) {
	cases := map[string]func(r *nativeRun, cancel func()){
		"new message": func(r *nativeRun, _ func()) {
			r.history = append(r.history, Message{Role: "user", Text: "Do not publish."})
		},
		"longer history": func(r *nativeRun, _ func()) {
			r.history = slices.Insert(r.history, 1, Message{Role: "assistant", Text: "[Summary]"})
		},
		"changed history": func(r *nativeRun, _ func()) { r.history[0].Text = "[Summary] Do it." },
		"changed prompt":  func(r *nativeRun, _ func()) { r.system = " Never publish." },
		"changed list":    func(r *nativeRun, _ func()) { r.names = []string{"Artifact", "Read"} },
		"idle limit": func(r *nativeRun, _ func()) {
			r.cli.IdleTimeout = time.Nanosecond
			r.cli.EvictIdle()
		},
		"other conversation": func(r *nativeRun, _ func()) {
			r.cli.MaxParked = 1
			req := conversationRequest([]Message{{Role: "user", Text: "Hi."}})
			req.Conversation, req.Native = "c2", &NativeTools{Names: r.names, Record: func(Message) error { return nil }}
			if _, err := r.cli.Complete(context.Background(), req); err != nil {
				r.t.Error(err)
			}
		},
		"end of the run": func(r *nativeRun, cancel func()) {
			cancel()
			r.ctx = context.Background()
			// No later step is needed to end it.
			for deadline := time.Now().Add(5 * time.Second); len(r.cli.Parked()) > 0 && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			r.cli.ending.Wait()
		},
		"daemon stop": func(r *nativeRun, _ func()) { r.cli.Close() },
	}
	for question, f := range map[string]func() *nativeFixture{"call": waiting, "next request": selfRefused} {
		for name, between := range cases {
			t.Run(question+"/"+name, func(t *testing.T) {
				r, logs := newNativeRun(t, f(), "Artifact")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				r.ctx = ctx
				r.must()
				before := logs()
				between(r, cancel)
				if name == "end of the run" || name == "daemon stop" {
					assertGone(t, before)
				}
				_, _ = r.step() // a new process: its fixture asks again
				assertGone(t, before)
				rows, want := logs(), 2
				if name == "other conversation" {
					want = 3
				}
				if processes(rows) != want || len(hookDecisions(rows)) != 0 || goneOn(rows) != 0 || slices.Contains(r.states(), "allowed") {
					t.Fatalf("%d processes, decisions %q, %d went on, history %q", processes(rows), hookDecisions(rows), goneOn(rows), r.states())
				}
				if !slices.ContainsFunc(logged(rows, "frame"), func(raw json.RawMessage) bool {
					return strings.Contains(string(raw), "toolu_a") && strings.Contains(string(raw), "it has NOT run")
				}) {
					t.Fatal("the new process does not know that the call did not run")
				}
			})
		}
	}
}

// A step after the end of the run cannot use the process, even before its end
// was noticed, and Close waits for one that is already ending.
func TestClaudeCLINativeRunIsOver(t *testing.T) {
	r, _ := newNativeRun(t, waiting(), "Artifact")
	run, end := context.WithCancel(context.Background())
	r.ctx = run
	r.must()
	p := r.cli.take("c1") // stops the watcher
	end()
	req := conversationRequest(r.history)
	req.Native = &NativeTools{Names: r.names}
	history, err := claudeHistory(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.resume(history, claudeConfigOf(req), true); ok {
		t.Fatal("a later run may answer")
	}
	p.reap()

	cli, logs := fakeClaudeCLI(t, waiting().write(t), "FAKE_CLAUDE_GRANDCHILD=1") // ends slowly
	run, end = context.WithCancel(context.Background())
	req = conversationRequest([]Message{{Role: "user", Text: "Do it."}})
	req.Native = &NativeTools{Names: []string{"Artifact"}}
	if _, err := cli.Complete(run, req); err != nil {
		t.Fatal(err)
	}
	end()
	for deadline := time.Now().Add(5 * time.Second); len(cli.Parked()) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the process outlives its run")
		}
	}
	cli.Close()
	assertGone(t, logs())
}

// The session of a process that ended with an open question is not resumed.
func TestClaudeCLINativeOpenQuestionIsNotResumed(t *testing.T) {
	r, _ := newNativeRun(t, waiting(), "Artifact")
	db, conversation := sessionStore(t)
	r.cli.Home, r.cli.Sessions = t.TempDir(), db
	req := conversationRequest(r.history)
	req.Conversation, req.Native = conversation, &NativeTools{Names: r.names}
	if _, err := r.cli.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	r.cli.Close()
	if record, found, err := db.CLISession(context.Background(), conversation, ClaudeCLIProvider); err != nil || !found || record.Fingerprint != "" {
		t.Fatalf("record = %+v, %v, %v", record, found, err)
	}
}

// Stop between two answers: the second call is not allowed any more.
func TestClaudeCLINativeStopBetweenAnswers(t *testing.T) {
	f := (&nativeFixture{}).init(`["Read"]`).say("m1", nativeUse("toolu_a", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_a", read)
	f.say("m1", nativeUse("toolu_b", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_b", read).stop("tool_use").wait()
	r, _ := newNativeRun(t, f, "Read")
	r.must()
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx, r.recorded = ctx, func(string) { cancel() }
	if _, err := r.step(); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	r.expect("requested", "requested", "allowed")
}

// Stop while the call runs: unknown, and nothing runs it again.
func TestClaudeCLINativeStopWhileItRuns(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`).say("m1", nativeUse("toolu_a", "Artifact", `{}`))
	f.hook("PreToolUse", "Artifact", "toolu_a", read).stop("tool_use").wait().add(`{"_sleep":30}`)
	r, logs := newNativeRun(t, f, "Artifact")
	r.must()
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	r.recorded = func(string) {
		go func() {
			for len(hookDecisions(logs())) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
		}()
	}
	if _, err := r.step(); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	r.expect("requested", "allowed")
	assertGone(t, logs())
}

// A goal status on the newest row does not cost the process and reaches the
// model with the leave to go on, also when no call was left to allow.
func TestClaudeCLINativeKeepsHostNotes(t *testing.T) {
	for _, f := range []*nativeFixture{waiting(), selfRefused().say("m3", `{"type":"text","text":"Done."}`).stop("end_turn").result()} {
		r, logs := newNativeRun(t, f, "Artifact")
		r.must()
		r.history[len(r.history)-1].Text += goalNotice
		r.must()
		n := 0
		for _, raw := range logged(logs(), "frame") {
			if strings.Contains(string(raw), "additionalContext") && strings.Contains(string(raw), "finish the sum") {
				n++
			}
		}
		if n != 1 || processes(logs()) != 1 {
			t.Fatalf("the model got the note %d times, %d processes", n, processes(logs()))
		}
	}
}

func TestClaudeCLINativeConnectors(t *testing.T) {
	servers := `{"mcpServers":[{"name":"claude.ai Notes","status":"connected","config":{"type":"claudeai-proxy","url":"https://notes.invalid/mcp","id":"mcpsrv_1"}},{"name":"claude.ai Mail","status":"needs-auth","config":{"type":"claudeai-proxy","url":"https://mail.invalid/mcp","id":"mcpsrv_2"}}]}`
	f := (&nativeFixture{}).init(`[]`)
	f.say("m1", nativeUse("toolu_n", "mcp__claude_ai_Notes__read", `{}`)).hook("PreToolUse", "mcp__claude_ai_Notes__read", "toolu_n", read).stop("tool_use").wait()
	f.answer("toolu_n", false, `[]`)
	f.say("m2", `{"type":"text","text":"Read."}`).stop("end_turn").result()
	cli, logs := fakeClaudeCLI(t, f.write(t), "FAKE_CLAUDE_SERVERS="+servers)
	history := &nativeLog{}
	messages := []Message{{Role: "user", Text: "Read the notes."}}
	r := &nativeRun{t: t, cli: cli, ctx: context.Background(), names: []string{"claude.ai Notes"}, history: messages}
	r.must()
	if result := r.must(); result.Text != "Read." {
		t.Fatalf("result = %+v", result)
	}
	r.expect("requested", "allowed", "finished", "Read.")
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
	if _, err := cli.Complete(context.Background(), req); err == nil || !strings.Contains(err.Error(), `"claude.ai Mail" is not connected`) {
		t.Fatalf("signed-out connector: %v", err)
	}
}

func TestClaudeCLINativeToolMissing(t *testing.T) {
	cli, _ := fakeClaudeCLI(t, (&nativeFixture{}).init(`["Read"]`).write(t))
	_, err := cli.Complete(context.Background(), (&nativeLog{}).request([]Message{{Role: "user", Text: "x"}}, "Read", "Artefact"))
	if err == nil || !strings.Contains(err.Error(), `no tool "Artefact"`) {
		t.Fatalf("err = %v", err)
	}
	for _, name := range []string{"", "default", "Bash(ls)", "Read,Write", "mcp__x", "claude.ai ", "claude.ai", "claude.ai A\nBash", "Task", "Agent", "Workflow", "SendMessage", "SendToProject", "RemoteTrigger", "Monitor", "ScheduleWakeup", "CronCreate"} {
		if ValidateNativeTools([]string{name}) == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if err := ValidateNativeTools([]string{"Artifact", "claude.ai Gmail"}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCLIOfferedNativeTools(t *testing.T) {
	servers := `{"mcpServers":[{"name":"stead","status":"connected"},{"name":"claude.ai Notes","status":"connected","config":{"type":"claudeai-proxy","url":"https://notes.invalid/mcp","id":"1"}},{"name":"claude.ai Mail","status":"needs-auth","config":{"type":"claudeai-proxy","url":"https://mail.invalid/mcp","id":"2"}},{"name":"claude.ai Down","status":"failed","config":{"type":"claudeai-proxy","url":"https://down.invalid/mcp","id":"3"}}]}`
	cli, logs := fakeClaudeCLI(t, "text", "FAKE_CLAUDE_SERVERS="+servers, `FAKE_CLAUDE_TOOLS=["Artifact","Read","mcp__stead__python_repl"]`)
	tools, err := cli.OfferedTools(context.Background())
	if err != nil || !slices.Equal(tools, []string{"Artifact", "Read"}) {
		t.Fatalf("tools = %q, %v", tools, err)
	}
	connectors, err := cli.OfferedConnectors(context.Background())
	if err != nil || !slices.Equal(connectors, []NativeConnector{{Name: "claude.ai Notes"}, {Name: "claude.ai Mail", SignIn: true}, {Name: "claude.ai Down", Unavailable: true}}) {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	users := 0
	for _, raw := range logged(logs(), "frame") {
		var frame struct {
			Type        string `json:"type"`
			ShouldQuery *bool  `json:"shouldQuery"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == "user" {
			if users++; frame.ShouldQuery == nil || *frame.ShouldQuery {
				t.Fatalf("a list made a model request: %s", raw)
			}
		}
	}
	if users != 1 {
		t.Fatalf("%d user frames", users)
	}
	cli, _ = fakeClaudeCLI(t, "text", `FAKE_CLAUDE_TOOLS=["Read"]`, "FAKE_CLAUDE_ACK_TURNS=1")
	if _, err := cli.OfferedTools(context.Background()); err == nil || !strings.Contains(err.Error(), "without a model request") {
		t.Fatalf("a list that cost a request passed: %v", err)
	}
}

// What a CLI does against its own protocol ends the step and the process.
func TestClaudeCLINativeProtocol(t *testing.T) {
	start := func() *nativeFixture {
		return (&nativeFixture{}).init(`["Artifact","Read"]`).say("m1", nativeUse("toolu_a", "Read", `{}`))
	}
	asked := func() *nativeFixture {
		return start().hook("PreToolUse", "Read", "toolu_a", read).stop("tool_use").wait()
	}
	for name, c := range map[string]struct {
		f     *nativeFixture
		steps int
		want  string
	}{
		"same ID in a response":     {start().say("m1", nativeUse("toolu_a", "Read", `{}`)), 1, "ID twice"},
		"same ID as python_repl":    {start().say("m1", strings.ReplaceAll(pythonUse, "toolu_py", "toolu_a")), 1, "ID twice"},
		"same ID as the last call":  {asked().answer("toolu_a", false, `"x"`).say("m2", nativeUse("toolu_a", "Read", `{}`)), 2, "ID twice"},
		"question names another":    {start().hook("PreToolUse", "Artifact", "toolu_a", read), 1, "another call"},
		"later question too":        {start().say("m1", nativeUse("toolu_b", "Read", `{}`)).hook("PreToolUse", "Read", "toolu_a", read).stop("tool_use").wait().hook("PreToolUse", "Artifact", "toolu_b", read), 2, "another call"},
		"question asked twice":      {asked().hook("PreToolUse", "Read", "toolu_a", read), 2, "twice"},
		"question with a deletion":  {(&nativeFixture{}).init(`["Artifact","Read"]`).say("m1", nativeUse("toolu_a", "Artifact", `{"action":"read"}`)).hook("PreToolUse", "Artifact", "toolu_a", `"tool_input":{"action":"delete"}`).stop("tool_use").wait(), 2, "another input"},
		"deletion after the leave":  {(&nativeFixture{}).init(`["Artifact","Read"]`).say("m1", nativeUse("toolu_a", "Artifact", `{"action":"read"}`)).hook("PreToolUse", "Artifact", "toolu_a", read).stop("tool_use").wait().ask(`{"subtype":"can_use_tool","tool_name":"Artifact","tool_use_id":"toolu_a","input":{"action":"delete"}}`), 2, "other than python_repl"},
		"leave for another tool":    {asked().ask(`{"subtype":"can_use_tool","tool_name":"Artifact","tool_use_id":"toolu_a","input":{}}`), 2, "other than python_repl"},
		"result left out":           {asked().say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result(), 2, "without the results"},
		"permission not given":      {start().hook("PreToolUse", "Read", "toolu_a", read).ask(`{"subtype":"can_use_tool","tool_name":"Read","tool_use_id":"toolu_a","input":{}}`), 1, "other than python_repl"},
		"turn ends after the call":  {start().stop("tool_use").result(), 1, "without the results"},
		"output limit in a call":    {start().hook("PreToolUse", "Read", "toolu_a", read).stop("max_tokens"), 1, "max_tokens"},
		"output limit, no question": {start().stop("max_tokens"), 1, "max_tokens"},
	} {
		t.Run(name, func(t *testing.T) {
			r, logs := newNativeRun(t, c.f, "Artifact", "Read")
			for range c.steps - 1 {
				r.must()
			}
			if _, err := r.step(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v", err)
			}
			assertGone(t, logs())
		})
	}
}

// Without its questions the CLI gets no native tools.
func TestClaudeCLINativeNeedsTheQuestions(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, waiting().write(t), "FAKE_CLAUDE_NO_HOOKS=1")
	messages := []Message{{Role: "user", Text: "x"}}
	if _, err := cli.Complete(context.Background(), (&nativeLog{}).request(messages, "Artifact")); !errors.Is(err, errNativeUnavailable) || !strings.Contains(err.Error(), "refused to ask") {
		t.Fatalf("err = %v", err)
	}
	assertGone(t, logs())
	if _, err := cli.Complete(context.Background(), (&nativeLog{}).request(messages, "Task")); !errors.Is(err, errNativeUnavailable) || processes(logs()) != 1 {
		t.Fatalf("a stored list with a refused name: %v", err)
	}

	defer func(d time.Duration) { questionTimeout = d }(questionTimeout)
	questionTimeout = 100 * time.Millisecond
	r, logs := newNativeRun(t, (&nativeFixture{}).init(`["Read"]`).say("m1", nativeUse("toolu_a", "Read", `{}`)).stop("tool_use"), "Read")
	if _, err := r.step(); !errors.Is(err, errNativeUnavailable) || !strings.Contains(err.Error(), "did not ask") {
		t.Fatalf("err = %v", err)
	}
	assertGone(t, logs())
}

// A tool's command runs in a session of its own. It ends with the CLI, which
// is frozen first and cannot tell the model about it.
func TestClaudeCLINativeStopEndsCommands(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, waiting().write(t), "FAKE_CLAUDE_COMMAND=1")
	dir := t.TempDir()
	r := &nativeRun{t: t, cli: cli, ctx: context.Background(), names: []string{"Artifact"}, history: []Message{{Role: "user", Text: "Do it."}}}
	r.must()
	all := pids(logs())
	if len(all) != 3 {
		t.Fatalf("pids = %v", all)
	}
	// The first list lacks the last process, as if it had started just after.
	ps := fmt.Sprintf(`#!/bin/sh
cd '%s'
/bin/ps -axo pid=,stat= >> states
if [ -e later ]; then exec /bin/ps "$@"; fi
touch later
/bin/ps "$@" | awk '$1 != %d'
`, dir, all[2])
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(ps), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cli.Close()
	for _, pid := range all {
		for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("process %d of %v is left", pid, all)
			}
		}
	}
	if how := logged(logs(), "ended"); len(how) != 0 {
		t.Fatalf("the CLI saw the end: %s", how)
	}
	states, _ := os.ReadFile(filepath.Join(dir, "states"))
	first := map[int]string{}
	for line := range strings.Lines(string(states)) {
		var pid int
		var state string
		if _, err := fmt.Sscan(line, &pid, &state); err == nil && first[pid] == "" {
			first[pid] = state
		}
	}
	if !strings.HasPrefix(first[all[0]], "T") {
		t.Fatalf("the CLI was %q while its commands were looked up", first[all[0]])
	}
}

// Without a list of processes the CLI still ends, and the history says that
// the work of the running call may not have.
func TestClaudeCLINativeStopWithoutProcessList(t *testing.T) {
	for name, script := range map[string]string{"fails": "exit 1", "is empty": "exit 0", "lacks the CLI": "echo 1 0", "fails after a list": `/bin/ps "$@"; exit 1`} {
		t.Run(name, func(t *testing.T) {
			f := (&nativeFixture{}).init(`["Bash"]`).say("m1", nativeUse("toolu_a", "Bash", `{}`))
			f.hook("PreToolUse", "Bash", "toolu_a", read).stop("tool_use").wait().add(`{"_sleep":30}`)
			r, logs := newNativeRun(t, f, "Bash")
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			r.must()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.ctx = ctx
			r.recorded = func(state string) {
				if state == "allowed" {
					cancel()
				}
			}
			if _, err := r.step(); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			r.expect("requested", "allowed", "stopped")
			if text := r.history[3].Text; !strings.Contains(text, "STILL BE RUNNING") || !strings.Contains(text, "toolu_a") {
				t.Fatalf("row = %q", text)
			}
			assertGone(t, logs())
		})
	}
}

// A process that has the ID of an ended command by the next list is let go,
// not killed, and a ps that hangs does not hold a Stop.
func TestClaudeCLINativeStopSparesOthers(t *testing.T) {
	start := func() int {
		cmd := exec.Command("sleep", "60")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	cli, other := start(), start()
	dir := t.TempDir()
	state := func() string {
		out, _ := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(other)).Output()
		return strings.TrimSpace(string(out))
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, later := range map[string]string{
		"other start":  fmt.Sprintf("echo %d 1 Fri Jan 2 00:00:00 2026", other),
		"list fails":   "exit 1",
		"list is late": "exec sleep 60",
	} {
		_ = os.Remove(filepath.Join(dir, "later"))
		script := fmt.Sprintf(`#!/bin/sh
cd '%s'
echo %d 1 Thu Jan 1 00:00:00 2026
if [ -e later ]; then
	%s
	exit
fi
touch later
echo %d %d Thu Jan 1 00:00:00 2026
`, dir, cli, later, other, cli)
		if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if killTree(cli) {
			t.Errorf("%s: reported as complete", name)
		}
		if took := time.Since(began); took > treeTimeout+2*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
		if got := state(); got == "" || strings.HasPrefix(got, "T") || strings.HasPrefix(got, "Z") {
			t.Errorf("%s: the other process is %q", name, got)
		}
	}
}
