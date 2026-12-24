package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	r.history = append(r.history, Message{Role: "user", Text: "Thanks."})
	if fifth := r.must(); fifth.Text != "Bye." {
		t.Fatalf("fifth = %+v", fifth)
	}
	rows := logs()
	argv := argvOf(rows)
	if processes(rows) != 1 || flag(argv, "--tools") != "Artifact,Read" || flag(argv, "--disallowedTools") != "ArtifactComments,ArtifactData" || !slices.Contains(argv, "--safe-mode") {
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
			if got := hookDecisions(logs()); !slices.Equal(got, []string{"deny"}) || slices.Contains(r.states(), "allowed") {
				t.Fatalf("decisions %q, history %q", got, r.states())
			}
		})
	}
}

// The CLI refuses an invalid call without asking and goes on at once: both
// the call and the step boundary stay.
func TestClaudeCLINativeCallRefusedByTheCLI(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_a", "Artifact", `{"url":"bad"}`)).answer("toolu_a", true, `"not an artifact URL"`).stop("tool_use")
	f.say("m2", nativeUse("toolu_b", "Artifact", `{}`)).hook("PreToolUse", "Artifact", "toolu_b", read).stop("tool_use").wait()
	f.answer("toolu_b", false, `"ok"`).say("m3", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Artifact")
	if first := r.must(); first.Usage == nil {
		t.Fatal("usage of the first response lost")
	}
	r.expect("requested", "failed")
	if second := r.must(); second.Usage == nil || len(hookDecisions(logs())) != 0 {
		t.Fatalf("second = %+v, decisions %q", second, hookDecisions(logs()))
	}
	r.expect("requested", "failed", "requested")
	r.must()
	r.expect("requested", "failed", "requested", "allowed", "finished", "Done.")
	if processes(logs()) != 1 {
		t.Fatal("the refusal cost the process")
	}
}

func TestClaudeCLINativeRefusals(t *testing.T) {
	f := (&nativeFixture{}).init(`["Artifact"]`)
	f.say("m1", nativeUse("toolu_d", "Artifact", `{"action":"delete","url":"u"}`)).hook("PreToolUse", "Artifact", "toolu_d", read).stop("tool_use").wait()
	f.answer("toolu_d", true, `"refused"`)
	// A call that no response of the model has would wait for ever.
	f.ask(`{"subtype":"hook_callback","callback_id":"PreToolUse","input":{"hook_event_name":"PreToolUse","tool_name":"Artifact","tool_use_id":"toolu_inner","agent_id":"a1","tool_input":{}}}`).wait()
	f.say("m2", nativeUse("toolu_x", "Bash", `{"command":"ls"}`))
	r, logs := newNativeRun(t, f, "Artifact")
	r.must()
	r.expect("refused")
	if _, err := r.step(); err == nil || !strings.Contains(err.Error(), "unsupported_tool_call") {
		t.Fatalf("a tool that was not named: %v", err)
	}
	r.expect("refused")
	if got := hookDecisions(logs()); !slices.Equal(got, []string{"deny", "deny"}) {
		t.Fatalf("decisions = %q", got)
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
		"changed list":    func(r *nativeRun, _ func()) { r.names = []string{"Artifact", "claude.ai Notes"} },
		"idle limit": func(r *nativeRun, _ func()) {
			r.cli.IdleTimeout = time.Nanosecond
			r.cli.EvictIdle()
		},
		"end of the run": func(r *nativeRun, cancel func()) {
			cancel()
			r.ctx = context.Background()
		},
		"daemon stop": func(r *nativeRun, _ func()) { r.cli.Close() },
	}
	for name, between := range cases {
		t.Run(name, func(t *testing.T) {
			r, logs := newNativeRun(t, waiting(), "Artifact")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.ctx = ctx
			r.must()
			before := logs()
			between(r, cancel)
			if name == "end of the run" {
				// No later step is needed to end it.
				for deadline := time.Now().Add(5 * time.Second); len(r.cli.Parked()) > 0 && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
				r.cli.ending.Wait()
				assertGone(t, before)
			}
			if name == "changed list" {
				r.names = []string{"Artifact"}
				r.history = append(r.history, Message{Role: "user", Text: "Go on."})
			}
			_, _ = r.step() // a new process: its fixture asks again
			assertGone(t, before)
			rows := logs()
			if processes(rows) != 2 || len(hookDecisions(rows)) != 0 || slices.Contains(r.states(), "allowed") {
				t.Fatalf("%d processes, decisions %q, history %q", processes(rows), hookDecisions(rows), r.states())
			}
			if !slices.ContainsFunc(logged(rows, "frame"), func(raw json.RawMessage) bool {
				return strings.Contains(string(raw), "toolu_a") && strings.Contains(string(raw), "it has NOT run")
			}) {
				t.Fatal("the new process does not know that the call did not run")
			}
		})
	}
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
// model with the answer.
func TestClaudeCLINativeKeepsHostNotes(t *testing.T) {
	r, logs := newNativeRun(t, waiting(), "Artifact")
	r.must()
	r.history[len(r.history)-1].Text += goalNotice
	if result := r.must(); result.Text != "Done." || processes(logs()) != 1 {
		t.Fatalf("result = %+v, %d processes", result, processes(logs()))
	}
	if !slices.ContainsFunc(logged(logs(), "frame"), func(raw json.RawMessage) bool {
		return strings.Contains(string(raw), "additionalContext") && strings.Contains(string(raw), "finish the sum")
	}) {
		t.Fatal("the note did not reach the model")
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
	for _, name := range []string{"", "default", "Bash(ls)", "Read,Write", "mcp__x", "claude.ai ", "claude.ai", "claude.ai A\nBash", "Task", "Agent"} {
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
	for _, raw := range logged(logs(), "frame") {
		if strings.Contains(string(raw), `"type": "user"`) && !strings.Contains(string(raw), `"shouldQuery": false`) {
			t.Fatalf("a list made a model request: %s", raw)
		}
	}
}
