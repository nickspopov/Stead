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
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the agy-mcp relay that the fake agy starts.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--socket" {
		if err := AgyMCPRelay(os.Args[2], os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeAgy(t *testing.T, scenario string) (*Agy, func() []fakeLog) {
	t.Helper()
	dir := t.TempDir()
	script, err := os.ReadFile(filepath.Join("testdata", "agy", "fake_agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(dir, "agy")
	if err = os.WriteFile(command, append([]byte("#!"+boundaryPython(t)+"\n"), script...), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "log.jsonl")
	environ := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "USER=owner", "GEMINI_API_KEY=must-not-pass", "GOOGLE_API_KEY=must-not-pass"}
	agy := &Agy{Command: command, Env: append(AgyEnvironment(environ), "FAKE_AGY_LOG="+logPath, "FAKE_AGY_SCENARIO="+scenario), MCPCommand: []string{os.Args[0]}}
	// A short TMPDIR keeps the MCP socket path within the unix socket limit.
	tmp, err := os.MkdirTemp("", "agyt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(func() {
		agy.Close()
		// Retirement after a run ends reaps in the background.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			left, _ := filepath.Glob(filepath.Join(tmp, "stead-agy-*"))
			if len(left) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("provider left work dirs: %v", left)
				break
			}
		}
		os.RemoveAll(tmp)
	})
	return agy, func() []fakeLog {
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		var rows []fakeLog
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var row fakeLog
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		return rows
	}
}

func agyRequest(messages ...Message) Request {
	return Request{Provider: AgyProvider, Model: "gemini-4-neon", Thinking: "low", System: "You are Stead.", Conversation: "c1", Messages: messages}
}

func prompts(t *testing.T, rows []fakeLog) []string {
	t.Helper()
	var out []string
	for _, raw := range logged(rows, "prompt") {
		var blocks []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &blocks); err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, b := range blocks {
			texts = append(texts, b.Text)
		}
		out = append(out, strings.Join(texts, "|"))
	}
	return out
}

func served(t *testing.T, rows []fakeLog) []string {
	t.Helper()
	var out []string
	for _, raw := range logged(rows, "served") {
		var result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		out = append(out, result.Content[0].Text)
	}
	return out
}

func TestAgyToolStepParksAndResumes(t *testing.T) {
	agy, logs := fakeAgy(t, "tool")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "compute"}}
	first, err := agy.Complete(ctx, agyRequest(messages...))
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "Let me compute. " || len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "python_repl" || string(first.ToolCalls[0].Arguments) != `{"code":"print(6*7)"}` || first.Usage == nil || *first.Usage != (Usage{}) {
		t.Fatalf("first = %+v", first)
	}
	messages = recordStep(messages, first, kernelOutput)
	second, err := agy.Complete(ctx, agyRequest(messages...))
	if err != nil {
		t.Fatal(err)
	}
	if second.Text != `Kernel said {"stdout": "42\n"}. ` || len(second.ToolCalls) != 0 || second.Usage == nil ||
		*second.Usage != (Usage{Input: 100, Output: 20, CacheRead: 50, TotalTokens: 170}) {
		t.Fatalf("second = %+v usage %+v", second, second.Usage)
	}
	messages = append(recordStep(messages, second, kernelOutput), Message{Role: "user", Text: "again"})
	if _, err = agy.Complete(ctx, agyRequest(messages...)); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	// One process loads the catalog; one serves the conversation.
	if n := len(pids(rows)); n != 2 {
		t.Fatalf("processes = %d, want one parked process", n)
	}
	if got := prompts(t, rows); !slices.Equal(got, []string{"compute", "again"}) {
		t.Fatalf("prompts = %q", got)
	}
	if got := served(t, rows); !slices.Equal(got, []string{`{"stdout": "42\n"}`}) {
		t.Fatalf("served = %q", got)
	}
	var argv []string
	_ = json.Unmarshal(logged(rows, "argv")[0], &argv)
	for _, flag := range []string{"acp", "--gemini-dir", "--disable-telemetry", "--include-default-customizations=false", "--agent"} {
		if !slices.Contains(argv, flag) {
			t.Fatalf("argv %q lacks %s", argv, flag)
		}
	}
	var agent string
	_ = json.Unmarshal(logged(rows, "agent")[1], &agent)
	if !strings.Contains(agent, "excludeDefaultComponents: true") || !strings.Contains(agent, "inheritMcp: true") || !strings.HasSuffix(agent, "# Stead\n") {
		t.Fatalf("agent = %q", agent)
	}
	var session struct {
		Meta struct {
			Antigravity struct {
				SystemPrompt struct {
					Append string `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	_ = json.Unmarshal(logged(rows, "new")[1], &session)
	if session.Meta.Antigravity.SystemPrompt.Append != "You are Stead." {
		t.Fatalf("session/new = %s", logged(rows, "new")[1])
	}
	var env []string
	_ = json.Unmarshal(logged(rows, "env")[0], &env)
	if slices.Contains(env, "GEMINI_API_KEY") || slices.Contains(env, "GOOGLE_API_KEY") {
		t.Fatalf("env passed API keys: %q", env)
	}
	var configs []map[string]string
	all := logged(rows, "config")
	for _, raw := range all[len(all)-2:] {
		var c map[string]string
		_ = json.Unmarshal(raw, &c)
		configs = append(configs, map[string]string{c["configId"]: c["value"]})
	}
	if len(configs) != 2 || configs[0]["model"] != "gemini-4-neon" || configs[1]["thought_level"] != "low" {
		t.Fatalf("config = %v", configs)
	}
	var tools struct {
		Tools []map[string]any `json:"tools"`
	}
	_ = json.Unmarshal(logged(rows, "mcp-tools/list")[0], &tools)
	if len(tools.Tools) != 1 || tools.Tools[0]["name"] != "python_repl" {
		t.Fatalf("tools = %+v", tools)
	}
}

func TestAgyDivergenceStartsFreshWithTranscript(t *testing.T) {
	agy, logs := fakeAgy(t, "tool")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "compute"}}
	first, err := agy.Complete(ctx, agyRequest(messages...))
	if err != nil {
		t.Fatal(err)
	}
	// The engine dropped the call and the owner wrote again: history no longer extends the parked step.
	messages = recordStep(messages, first, kernelOutput)
	messages[0].Text = "compute, edited"
	messages = append(messages, Message{Role: "user", Text: "continue"})
	if _, err = agy.Complete(ctx, agyRequest(messages...)); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	if n := len(pids(rows)); n != 3 {
		t.Fatalf("processes = %d, want a fresh one", n)
	}
	got := prompts(t, rows)
	if len(got) != 2 {
		t.Fatalf("prompts = %q", got)
	}
	for _, want := range []string{"[Stead transcript", "<user>\ncompute, edited\n</user>", `<tool_call id="` + first.ToolCalls[0].ID + `" name="python_repl">` + "\nprint(6*7)\n</tool_call>", "<tool_result", "[End of transcript.]\n|continue"} {
		if !strings.Contains(got[1], want) {
			t.Fatalf("fresh prompt %q lacks %q", got[1], want)
		}
	}
	// A changed system prompt also needs a new process.
	messages = append(recordStep(messages, Result{Text: "done"}, kernelOutput), Message{Role: "user", Text: "next"})
	req := agyRequest(messages...)
	req.System = "You are Stead, revised."
	if _, err = agy.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	if n := len(pids(logs())); n != 4 {
		t.Fatalf("processes = %d after a system prompt change", n)
	}
}

func TestAgyExpiredToolCallStartsFresh(t *testing.T) {
	agy, logs := fakeAgy(t, "tool")
	saved := agyToolDeadline
	agyToolDeadline = 0
	t.Cleanup(func() { agyToolDeadline = saved })
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "compute"}}
	first, err := agy.Complete(ctx, agyRequest(messages...))
	if err != nil {
		t.Fatal(err)
	}
	messages = recordStep(messages, first, kernelOutput)
	if _, err = agy.Complete(ctx, agyRequest(messages...)); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	got := prompts(t, rows)
	if n := len(pids(rows)); n != 3 || len(got) != 2 || !strings.Contains(got[1], "<tool_result id=\""+first.ToolCalls[0].ID+"\">\n{\"stdout\": \"42\\n\"}") ||
		!strings.HasSuffix(got[1], "Continue from the end of the transcript.") {
		t.Fatalf("processes = %d, prompts = %q", n, got)
	}
}

func TestAgyParallelCallsServedOnePerStep(t *testing.T) {
	agy, logs := fakeAgy(t, "parallel")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "two"}}
	var texts []string
	for step := 0; step < 3; step++ {
		result, err := agy.Complete(ctx, agyRequest(messages...))
		if err != nil {
			t.Fatal(err)
		}
		if step < 2 && len(result.ToolCalls) != 1 || step == 2 && len(result.ToolCalls) != 0 {
			t.Fatalf("step %d = %+v", step, result)
		}
		texts = append(texts, result.Text)
		messages = recordStep(messages, result, func(c ToolCall) string {
			if strings.Contains(string(c.Arguments), "6*7") {
				return "42"
			}
			return "43"
		})
	}
	if texts[2] != "Got 42 and 43" || len(pids(logs())) != 2 {
		t.Fatalf("texts = %q", texts)
	}
}

func TestAgyRejectsOtherTools(t *testing.T) {
	agy, logs := fakeAgy(t, "deny")
	result, err := agy.Complete(context.Background(), agyRequest(Message{Role: "user", Text: "run ls"}))
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "run_command was deny" || len(result.ToolCalls) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if got := logged(logs(), "permission"); len(got) != 1 || !strings.Contains(string(got[0]), `"answer": "deny"`) {
		t.Fatalf("permissions = %s", got)
	}
}

func TestAgyCancelStopsProcess(t *testing.T) {
	agy, logs := fakeAgy(t, "stuck")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := agy.Complete(ctx, agyRequest(Message{Role: "user", Text: "wait"}))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	rows := logs()
	for _, pid := range pids(rows) {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("fake agy %d still exists: %v", pid, err)
		}
	}
	if len(logged(rows, "prompt")) != 1 {
		t.Fatal("prompt was not sent")
	}
}

func TestAgyStopReasonFails(t *testing.T) {
	agy, _ := fakeAgy(t, "max_tokens")
	_, err := agy.Complete(context.Background(), agyRequest(Message{Role: "user", Text: "long"}))
	if err == nil || !strings.Contains(err.Error(), "provider failed (agy_max_tokens)") {
		t.Fatalf("err = %v", err)
	}
}

// ACP's refusal stop reason ends the step without its partial text, and the
// next step replays the history in a new session.
func TestAgyRefusal(t *testing.T) {
	agy, logs := fakeAgy(t, "refusal")
	db, conversation := sessionStore(t)
	agy.Home, agy.Sessions = t.TempDir(), db
	ctx := context.Background()
	req := agyRequest(Message{Role: "user", Text: "hello"})
	req.Conversation = conversation
	result, err := agy.Complete(ctx, req)
	if FailureClass(err) != "provider_refusal: refusal" || result.Text != "" || result.ToolCalls != nil {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if _, found, _ := db.CLISession(ctx, conversation, AgyProvider); found || agy.take(conversation) != nil {
		t.Fatalf("refused session kept: recorded %v", found)
	}
	waitGone(t, logs())
	req.Messages = append(req.Messages, Message{Role: "user", Text: "go on"})
	if result, err = agy.Complete(ctx, req); err != nil || result.Text != "pong" {
		t.Fatalf("next step = %+v, %v", result, err)
	}
	rows := logs()
	if got := prompts(t, rows); !slices.Equal(got, []string{"hello", "hello|go on"}) || len(logged(rows, "resume")) != 0 {
		t.Fatalf("prompts = %q", got)
	}
}

func TestAgyCatalogAndThinking(t *testing.T) {
	agy, _ := fakeAgy(t, "text")
	ctx := context.Background()
	if agy.Models() != nil {
		t.Fatal("catalog loaded before an agy model was asked for")
	}
	if err := agy.ValidateAuthorization(ctx, AgyProvider, "gemini-4-neon", "medium"); err != nil {
		t.Fatal(err)
	}
	models := agy.Models()
	byID := map[string]Model{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if neon := byID["gemini-4-neon"]; neon.Name != "Gemini 4 Neon (agy)" || !slices.Equal(neon.ThinkingLevels, []string{"low", "medium", "high"}) || !neon.Reasoning || neon.ContextWindow != 1048576 {
		t.Fatalf("neon = %+v", neon)
	}
	if orch := byID["gemini-pro-orchestrator"]; orch.ThinkingLevels != nil || orch.Reasoning {
		t.Fatalf("orchestrator = %+v", orch)
	}
	if sonnet := byID["claude-sonnet-5-5"]; !slices.Equal(sonnet.ThinkingLevels, []string{"low"}) || sonnet.ContextWindow != 1000000 {
		t.Fatalf("sonnet = %+v", sonnet)
	}
	if !slices.Equal(ThinkingLevels(byID["gemini-4-neon"]), []string{"low", "medium", "high"}) {
		t.Fatal("ThinkingLevels does not use the model's levels")
	}
	if err := agy.ValidateModel(ctx, AgyProvider, "gemini-4-neon", "xhigh"); err == nil || !strings.Contains(err.Error(), "unsupported_thinking") {
		t.Fatalf("xhigh err = %v", err)
	}
	if err := agy.ValidateModel(ctx, AgyProvider, "gemini-4-neon-low", ""); err == nil || !strings.Contains(err.Error(), "unknown_model") {
		t.Fatalf("suffixed id err = %v", err)
	}
}

func TestAgyLoggedOutAndMissing(t *testing.T) {
	agy, _ := fakeAgy(t, "loggedout")
	err := agy.ValidateAuthorization(context.Background(), AgyProvider, "gemini-4-neon", "")
	if err == nil || !strings.Contains(err.Error(), "provider failed (agy_logged_out)") {
		t.Fatalf("err = %v", err)
	}
	missing := &Agy{Command: filepath.Join(t.TempDir(), "agy"), MCPCommand: []string{"unused"}}
	if err = missing.ValidateAuthorization(context.Background(), AgyProvider, "gemini-4-neon", ""); err == nil || !strings.Contains(err.Error(), "provider failed (agy_missing)") {
		t.Fatalf("missing err = %v", err)
	}
	if models := missing.Models(); len(models) != 0 {
		t.Fatalf("models = %+v", models)
	}
}

func TestAgyParallelLoadsStartOneProcess(t *testing.T) {
	agy, logs := fakeAgy(t, "text")
	router := &Router{Agy: agy}
	errs := make(chan error)
	for range 8 {
		go func() { errs <- router.PrepareModel(context.Background(), AgyProvider, "") }()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := len(pids(logs())); n != 1 || len(logged(logs(), "prompt")) != 0 {
		t.Fatalf("processes = %d, want one without a prompt", n)
	}
}

// A caller cancelled before a cold load starts no process: starting this
// command would fail with agy_missing.
func TestAgyCancelledLoadStartsNothing(t *testing.T) {
	agy := &Agy{Command: filepath.Join(t.TempDir(), "agy")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := agy.load(ctx); !errors.Is(err, context.Canceled) || agy.loading != nil {
		t.Fatalf("err = %v, loading = %v", err, agy.loading)
	}
}

// joinContext reports when a caller starts to wait on it.
type joinContext struct {
	context.Context
	waiting func()
}

func (c joinContext) Done() <-chan struct{} {
	c.waiting()
	return c.Context.Done()
}

// A caller that joins a load shares its failure and stops waiting when it is
// cancelled itself.
func TestAgyJoinedLoad(t *testing.T) {
	failure := errors.New("load failed")
	load := &agyLoad{done: make(chan struct{}), err: failure}
	agy := &Agy{loading: load}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := agy.load(joinContext{ctx, cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter err = %v", err)
	}
	close(load.done)
	if _, err := agy.load(context.Background()); err != failure {
		t.Fatalf("waiter err = %v", err)
	}
}

// A caller that joined a load loads on its own when the loading caller is cancelled.
func TestAgyJoinedLoadOutlivesCancelledLoader(t *testing.T) {
	agy, logs := fakeAgy(t, "text")
	// The first process never answers; the next one is the fake agy.
	fake := agy.Command
	agy.Command = filepath.Join(filepath.Dir(fake), "first-stalls")
	stalled := agy.Command + ".stalled"
	script := fmt.Sprintf("#!/bin/sh\nif mkdir '%s' 2>/dev/null; then exec sleep 60; fi\nexec '%s' \"$@\"\n", stalled, fake)
	if err := os.WriteFile(agy.Command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leader, waiter := make(chan error, 1), make(chan error, 1)
	go func() { _, err := agy.load(ctx); leader <- err }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(stalled); err == nil {
			break
		}
		select {
		case err := <-leader:
			t.Fatalf("leader returned before it was cancelled: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("leader started no process")
		}
	}
	joined := make(chan struct{})
	waiterCtx := joinContext{context.Background(), sync.OnceFunc(func() { close(joined) })}
	go func() { _, err := agy.load(waiterCtx); waiter <- err }()
	select {
	case <-joined:
	case err := <-waiter:
		t.Fatalf("waiter returned before joining: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("waiter did not join the load")
	}
	cancel()
	if err := <-leader; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v", err)
	}
	if err := <-waiter; err != nil || agy.Models() == nil {
		t.Fatalf("waiter after a cancelled load: %v", err)
	}
	if n := len(pids(logs())); n != 1 {
		t.Fatalf("waiter started %d processes", n)
	}
	waitGone(t, logs())
}

func TestRouterLoadsAgyCatalogOnlyForAgySelectors(t *testing.T) {
	agy, _ := fakeAgy(t, "text")
	dir := t.TempDir()
	router := &Router{Bridge: fakeBridge(t, `{"id":"request-1","ok":true,"result":[]}`+"\n"), Claude: &ClaudeCLI{}, Agy: agy}
	ctx := context.Background()
	if models, err := router.Models(ctx); err != nil || len(models) != len(claudeCLIModels) {
		t.Fatalf("models = %+v, %v", models, err)
	}
	if provider, model, err := router.ResolveModel(ctx, "agy/gemini-4-neon"); err != nil || provider != AgyProvider || model != "gemini-4-neon" {
		t.Fatalf("resolve = %s/%s, %v", provider, model, err)
	}
	if models, _ := router.Models(ctx); !slices.ContainsFunc(models, func(m Model) bool { return m.Provider == AgyProvider && m.ID == "gemini-4-neon" }) {
		t.Fatalf("models after resolve = %+v", models)
	}
	if err := router.PrepareModel(ctx, "openai-codex", "gpt-x"); err != nil {
		t.Fatal(err)
	}
	stale := RequestDumpPath(dir, "c0ffee")
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	router.Bridge.DumpDir = dir
	if _, err := router.Complete(ctx, Request{Provider: AgyProvider, Model: "gemini-4-neon", Conversation: "c0ffee", Messages: []Message{{Role: "user", Text: "ping"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale bridge dump kept: %v", err)
	}
}

// waitGone waits until every logged fake agy process has exited.
func waitGone(t *testing.T, rows []fakeLog) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, pid := range pids(rows) {
		for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			if time.Now().After(deadline) {
				t.Fatalf("fake agy %d still exists", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestAgyDiscardedStepStartsFresh(t *testing.T) {
	agy, logs := fakeAgy(t, "text")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "hello"}}
	if _, err := agy.Complete(ctx, agyRequest(messages...)); err != nil {
		t.Fatal(err)
	}
	// Steering discarded the answer: the next request has no assistant row for it.
	messages = append(messages, Message{Role: "user", Text: "steer"})
	if _, err := agy.Complete(ctx, agyRequest(messages...)); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	if got := prompts(t, rows); len(pids(rows)) != 3 || len(got) != 2 || got[1] != "hello|steer" {
		t.Fatalf("processes = %d, prompts = %q", len(pids(rows)), got)
	}
}

func TestAgyCancelWithPendingCallStopsProcess(t *testing.T) {
	agy, logs := fakeAgy(t, "tool")
	ctx, cancel := context.WithCancel(context.Background())
	result, err := agy.Complete(ctx, agyRequest(Message{Role: "user", Text: "compute"}))
	if err != nil || len(result.ToolCalls) != 1 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	cancel()
	waitGone(t, logs())
	if parked := agy.take("c1"); parked != nil {
		t.Fatal("process still parked after its run ended")
	}
}

func TestAgyCloseDuringStep(t *testing.T) {
	agy, logs := fakeAgy(t, "stuck")
	done := make(chan error, 1)
	go func() {
		_, err := agy.Complete(context.Background(), agyRequest(Message{Role: "user", Text: "wait"}))
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if data, _ := os.ReadFile(filepath.Join(filepath.Dir(agy.Command), "log.jsonl")); strings.Contains(string(data), `"prompt"`) {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("prompt not sent")
		}
	}
	agy.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("step succeeded after Close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not end the step")
	}
	waitGone(t, logs())
}

func TestAgyCancelUnblocksStalledWrite(t *testing.T) {
	agy, logs := fakeAgy(t, "deaf")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	// The prompt is far larger than a pipe buffer and agy no longer reads it.
	_, err := agy.Complete(ctx, agyRequest(Message{Role: "user", Text: strings.Repeat("x", 4<<20)}))
	if err == nil || time.Since(started) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
	waitGone(t, logs())
}

func TestAgyRejectsSummary(t *testing.T) {
	agy := &Agy{Command: "unused"}
	_, err := agy.Complete(context.Background(), Request{Provider: AgyProvider, Model: "gemini-4-neon", Purpose: "summary", ToolsDisabled: true, Messages: []Message{{Role: "user", Text: "x"}}})
	if err == nil || !strings.Contains(err.Error(), "provider failed (agy_summary_unsupported)") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgySweepStaleRemovesOrphans(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for name, owner := range map[string]string{"stead-agy-dead": strconv.Itoa(dead.Process.Pid), "stead-agy-live": strconv.Itoa(os.Getpid()), "stead-agy-old": "", "stead-agy-new": ""} {
		dir := filepath.Join(tmp, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if owner != "" {
			if err := os.WriteFile(filepath.Join(dir, agyOwnerFile), []byte(owner), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if name == "stead-agy-old" {
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	(&Agy{}).SweepStale()
	left, _ := filepath.Glob(filepath.Join(tmp, "stead-agy-*"))
	if want := []string{filepath.Join(tmp, "stead-agy-live"), filepath.Join(tmp, "stead-agy-new")}; !slices.Equal(left, want) {
		t.Fatalf("left = %q", left)
	}
}

func TestAgyCancelStalledToolResult(t *testing.T) {
	agy, logs := fakeAgy(t, "mcpdeaf")
	messages := []Message{{Role: "user", Text: "compute"}}
	first, err := agy.Complete(context.Background(), agyRequest(messages...))
	if err != nil || len(first.ToolCalls) != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	// agy no longer drains the MCP relay, so a large result blocks its write.
	messages = recordStep(messages, first, func(ToolCall) string { return strings.Repeat("x", 4<<20) })
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = agy.Complete(ctx, agyRequest(messages...))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 3*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
	rows := logs()
	if n := len(pids(rows)); n != 2 {
		t.Fatalf("processes = %d: a cancelled delivery must not start a fresh session", n)
	}
	waitGone(t, rows)
}

func TestAgyCancelDuringStartup(t *testing.T) {
	agy, logs := fakeAgy(t, "slowstart")
	if err := agy.ValidateAuthorization(context.Background(), AgyProvider, "gemini-4-neon", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(agy.Command), "log.jsonl.slow"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := agy.Complete(ctx, agyRequest(Message{Role: "user", Text: "hi"}))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 3*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
	waitGone(t, logs())
}

// Stop can win the race with parking a call: the parked entry must still be
// retired, whichever side runs first.
func TestAgyCancelAtParkRetires(t *testing.T) {
	agy := &Agy{MaxParked: 1 << 20}
	var reaped atomic.Int64
	const n = 2000
	for i := 0; i < n; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if i%2 == 0 {
			cancel()
		} else {
			defer cancel()
			go cancel()
		}
		p := &agyProc{pending: &agyCall{since: time.Now()}, used: time.Now(), reap: func() { reaped.Add(1) }}
		agy.park(ctx, fmt.Sprint("c", i), p)
	}
	for deadline := time.Now().Add(10 * time.Second); reaped.Load() < n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("reaped %d of %d", reaped.Load(), n)
		}
	}
	agy.mu.Lock()
	defer agy.mu.Unlock()
	if len(agy.parked) != 0 {
		t.Fatalf("%d cancelled calls still parked", len(agy.parked))
	}
}

// A retirement armed for an earlier parking must not retire a later one.
func TestAgyRetirementFencedByParking(t *testing.T) {
	agy := &Agy{}
	var reaped atomic.Int64
	p := &agyProc{pending: &agyCall{since: time.Now()}, used: time.Now(), reap: func() { reaped.Add(1) }}
	first, cancelFirst := context.WithCancel(context.Background())
	agy.park(first, "c", p)
	agy.mu.Lock()
	token := p.parking
	agy.mu.Unlock()
	if agy.take("c") != p {
		t.Fatal("not parked")
	}
	agy.park(context.Background(), "c", p)
	cancelFirst()
	agy.retire("c", p, token)
	if reaped.Load() != 0 || agy.take("c") != p {
		t.Fatal("stale retirement reaped the reparked process")
	}
}

func TestAgyFreshTranscriptFitsHalfTheWindow(t *testing.T) {
	rows := []Message{{Role: "user", Text: "TASK: build the thing"}}
	for i := 0; i < 50; i++ {
		rows = append(rows, Message{Role: "assistant", Text: fmt.Sprintf("step %02d %s", i, strings.Repeat("x", 1000))})
	}
	rows = append(rows, Message{Role: "user", Text: "latest"})
	blocks := freshInput(rows, 10000)
	transcript := blocks[0].(map[string]string)["text"]
	if len(transcript)+len("latest") > 10000 || blocks[1].(map[string]string)["text"] != "latest" {
		t.Fatalf("transcript %d bytes, blocks %d", len(transcript), len(blocks))
	}
	for _, want := range []string{"<user>\nTASK: build the thing\n</user>", "earlier rows omitted to fit the context window.]", "step 49 "} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("transcript lacks %q", want)
		}
	}
	if strings.Contains(transcript, "step 00 ") {
		t.Fatal("oldest middle row kept")
	}
	var omitted int
	if _, err := fmt.Sscanf(transcript[strings.Index(transcript, "\n[")+1:], "[%d earlier rows omitted", &omitted); err != nil || omitted+strings.Count(transcript, "<assistant>") != 50 {
		t.Fatalf("omitted = %d (%v), kept %d", omitted, err, strings.Count(transcript, "<assistant>"))
	}
	// A transcript within the limit is replayed whole.
	if whole := freshInput(rows[:3], 10000)[0].(map[string]string)["text"]; strings.Contains(whole, "omitted") || !strings.Contains(whole, "step 00 ") {
		t.Fatalf("short transcript = %q", whole)
	}
}

func TestAgyTranscriptEdges(t *testing.T) {
	big := strings.Repeat("x", 5000)
	render := func(rows []Message, limit int) string { return agyTranscript(rows, limit) }
	// The newest row and its call always stay, even alone over the limit.
	got := render([]Message{{Role: "user", Text: "TASK"}, {Role: "assistant", Text: "a1"}, {Role: "assistant", ToolCallID: "c9", ToolName: "python_repl", Arguments: `{"code":"show()"}`}, {Role: "tool", ToolCallID: "c9", ToolName: "python_repl", Text: big}}, 1000)
	if !strings.Contains(got, "TASK") || !strings.Contains(got, big) || !strings.Contains(got, `<tool_call id="c9"`) || !strings.Contains(got, "[1 earlier rows omitted") {
		t.Fatalf("newest group lost: %.300q", got)
	}
	// Rows before the first user row are dropped first and counted.
	got = render([]Message{{Role: "assistant", Text: "pre0 " + big}, {Role: "assistant", Text: "pre1 " + big}, {Role: "user", Text: "TASK"}, {Role: "assistant", Text: "mid " + big}, {Role: "assistant", Text: "new"}}, 7000)
	if strings.Contains(got, "pre0") || strings.Contains(got, "pre1") || !strings.Contains(got, "mid ") || !strings.Contains(got, "[2 earlier rows omitted") {
		t.Fatalf("leading rows: %.400q", strings.ReplaceAll(got, big, "…"))
	}
	// A cut never leaves a tool result without its call.
	got = render([]Message{{Role: "user", Text: "TASK"}, {Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"` + big + `"}`}, {Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: "r1"}, {Role: "assistant", Text: "new"}}, 1000)
	if strings.Contains(got, `<tool_result id="c1"`) || !strings.Contains(got, "[2 earlier rows omitted") {
		t.Fatalf("orphan result: %.400q", got)
	}
}
