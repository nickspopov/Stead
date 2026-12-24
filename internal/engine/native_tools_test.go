package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/tasks"
)

// nativeProvider plays the claude CLI with native tools: the first response
// of a run requests a publish, the next request allows it and answers.
type nativeProvider struct {
	requests  []provider.Request
	published int
	usage     *provider.Usage
	loop      bool   // request again instead of answering
	between   func() // after the first response
}

func hostRow(text string) provider.Message {
	return provider.Message{Role: "user", Text: "[host context] native tool " + text}
}

func (p *nativeProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.requests = append(p.requests, r)
	if r.Native == nil {
		return provider.Result{Text: "Published.", Usage: p.usage}, nil
	}
	ask := provider.Result{Text: "Publishing.", Usage: p.usage, NativeRows: []provider.Message{hostRow("requested: {}")}}
	if !strings.Contains(r.Messages[len(r.Messages)-1].Text, "native tool requested") {
		if p.between != nil {
			p.between()
		}
		return ask, nil
	}
	for _, m := range []provider.Message{hostRow("allowed: {}"), hostRow("finished: {}")} {
		if err := r.Native.Record(m); err != nil {
			return provider.Result{}, err
		}
	}
	p.published++
	if p.loop {
		return ask, nil
	}
	return provider.Result{Text: "Published.", Usage: p.usage}, nil
}

func nativeEngine(t *testing.T, p *nativeProvider) (*Engine, string) {
	t.Helper()
	e := taskEngine(t)
	e.Provider = p
	e.Config.Provider, e.Config.Model = provider.ClaudeCLIProvider, "sonnet"
	id, err := e.StartConversation(context.Background())
	if err == nil {
		err = e.SetNativeTool(context.Background(), id, "Artifact", true, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return e, id
}

func storedStates(t *testing.T, e *Engine, id string) []string {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range messages {
		text := strings.TrimPrefix(m.Text, "[host context] native tool ")
		if m.Source.Event == "native-tool" {
			text, _, _ = strings.Cut(text, ":")
		}
		out = append(out, text)
	}
	return out
}

func expectStored(t *testing.T, e *Engine, id string, want ...string) {
	t.Helper()
	if got := storedStates(t, e, id); !slices.Equal(got, want) {
		t.Fatalf("history = %q\nwant      %q", got, want)
	}
}

// Each response is a step of its own: usage, budget and the step limit apply
// before the call of the last response is allowed.
func TestNativeCallsStayInsideTheLimits(t *testing.T) {
	ctx := context.Background()
	t.Run("budget", func(t *testing.T) {
		p := &nativeProvider{usage: &provider.Usage{Input: 90, Output: 20, TotalTokens: 110}}
		e, id := nativeEngine(t, p)
		if err := e.ConfigureHarness(); err != nil {
			t.Fatal(err)
		}
		requestedGoal(t, e, id, 100)
		if _, err := e.Respond(ctx, id, "go"); !errors.Is(err, ErrGoalBudget) || p.published != 0 || len(p.requests) != 1 {
			t.Fatalf("err = %v, published %d, requests %d", err, p.published, len(p.requests))
		}
		expectStored(t, e, id, "go", "Publishing.", "requested")
	})
	t.Run("steps", func(t *testing.T) {
		p := &nativeProvider{loop: true}
		e, id := nativeEngine(t, p)
		e.Config.MaxSteps = 3
		if _, err := e.Respond(ctx, id, "go"); err != nil || len(p.requests) != 3 || p.published != 2 {
			t.Fatalf("err = %v, requests %d, published %d", err, len(p.requests), p.published)
		}
	})
}

// A message that arrives after the call was requested is read before it runs,
// at whatever point of the next step it comes.
func TestMessageBeforeANativeCall(t *testing.T) {
	for _, at := range []int{1, 2} { // the first drain of the next step, and the one just before the request
		p := &nativeProvider{}
		e, id := nativeEngine(t, p)
		drains, sent := 0, false
		next := func(_ context.Context, _ bool) ([]slack.SteeringInput, error) {
			messages, err := e.Store.Messages(context.Background(), id)
			if err != nil || sent || messages[len(messages)-1].Source.Event != "native-tool" {
				return nil, err
			}
			if drains++; drains < at {
				return nil, nil
			}
			sent = true
			return []slack.SteeringInput{{InputKey: "steer", Text: "do not publish"}}, nil
		}
		if _, err := e.RespondSteered(context.Background(), id, "root", "go", nil, next); err != nil {
			t.Fatal(err)
		}
		if !sent {
			t.Fatalf("drain %d never came", at)
		}
		want := []string{"go", "Publishing.", "requested", "do not publish"}
		if got := storedStates(t, e, id); !slices.Equal(got[:4], want) {
			t.Fatalf("history = %q", got)
		}
		if last := p.requests[1].Messages; last[len(last)-1].Text != "do not publish" {
			t.Fatalf("request after the message = %+v", last)
		}
	}
}

// The same for a message of a subagent, which comes through the task queue.
func TestTaskMessageBeforeANativeCall(t *testing.T) {
	ctx := context.Background()
	p := &nativeProvider{}
	e, id := nativeEngine(t, p)
	child, err := e.Tasks.Spawn(ctx, id, "sender", "do not dispatch fixture")
	if err != nil {
		t.Fatal(err)
	}
	sent := false
	next := func(context.Context, bool) ([]slack.SteeringInput, error) {
		messages, err := e.Store.Messages(ctx, id)
		if err != nil || sent || messages[len(messages)-1].Source.Event != "native-tool" {
			return nil, err
		}
		// The queue was read just before this, so only the last check sees it.
		sent = true
		_, err = e.Tasks.Send(ctx, child.ID, id, "stop", "do not publish")
		return nil, err
	}
	if _, err = e.RespondSteered(ctx, id, "root", "go", nil, next); err != nil || !sent {
		t.Fatalf("err = %v, sent %v", err, sent)
	}
	if got := storedStates(t, e, id); !strings.HasPrefix(got[3], "do not publish") {
		t.Fatalf("history = %q", got)
	}
}

// A change during a run applies from the next one.
func TestNativeToolsStayDuringARun(t *testing.T) {
	p := &nativeProvider{}
	e, id := nativeEngine(t, p)
	p.between = func() {
		if err := e.SetNativeTool(context.Background(), id, "Artifact", false, nil); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.Respond(context.Background(), id, "go"); err != nil || p.published != 1 {
		t.Fatalf("err = %v, published %d", err, p.published)
	}
	if _, err := e.Respond(context.Background(), id, "again"); err != nil || p.requests[len(p.requests)-1].Native != nil {
		t.Fatalf("the next run still has them: %v", err)
	}
}

// Refused calls stand before a python_repl response, whose calls and results
// stay together.
func TestNativeRowsOfAMixedResponse(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e, id := nativeEngine(t, &nativeProvider{})
	e.Config.Python, e.Config.KernelScript = python, script
	calls := 0
	e.Provider = &steeringProvider{complete: func(_ context.Context, r provider.Request, n int) (provider.Result, error) {
		if calls = n; n == 1 {
			return provider.Result{NativeRows: []provider.Message{hostRow("refused: {}")}, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "python_repl", Arguments: json.RawMessage(`{"code":"print(42)"}`)}}}, nil
		}
		return provider.Result{Text: "Done."}, nil
	}}
	if _, err = e.Respond(context.Background(), id, "go"); err != nil || calls != 2 {
		t.Fatalf("err = %v, calls %d", err, calls)
	}
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range messages {
		roles = append(roles, m.Role+"/"+m.Source.Event+"/"+m.ToolCallID)
	}
	if want := []string{"user//", "user/native-tool/", "assistant//", "assistant//c1", "tool//c1", "assistant//"}; !slices.Equal(roles, want) {
		t.Fatalf("history = %q", roles)
	}
}

func TestNativeToolsOfAChild(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		name, model, _ := strings.Cut(selector, "/")
		return name, model, nil
	}
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spawn := func(args string) (tasks.Agent, error) {
		raw, err := e.taskCapability(ctx, parent, "agents.spawn", json.RawMessage(args))
		var child tasks.Agent
		if err == nil {
			err = json.Unmarshal(raw, &child)
		}
		return child, err
	}
	if _, err = spawn(`{"name":"other","prompt":"x","model":"alternate/child","native_tools":["Artifact"]}`); err == nil || !strings.Contains(err.Error(), "need a conversation on claude-cli") {
		t.Fatalf("native tools off claude-cli: %v", err)
	}
	if _, err = spawn(`{"name":"bad","prompt":"x","model":"claude-cli/sonnet","native_tools":["Bash(ls)"]}`); err == nil {
		t.Fatal("accepted a permission rule as a tool name")
	}
	plain, err := spawn(`{"name":"plain","prompt":"x","model":"claude-cli/sonnet"}`)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := e.Store.GetState(ctx, "model/"+plain.ID); err != nil || strings.Contains(string(raw), "native") {
		t.Fatalf("state without native tools = %s, %v", raw, err)
	}
	child, err := spawn(`{"name":"design","prompt":"x","model":"claude-cli/sonnet","native_tools":["Artifact","claude.ai Gmail"]}`)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := e.Tasks.Spawn(ctx, child.ID, "nested", "x")
	if err != nil {
		t.Fatal(err)
	}

	p := &nativeProvider{}
	e.Provider = p
	for _, id := range []string{plain.ID, nested.ID} {
		if _, err = e.Respond(ctx, id, "go"); err != nil || p.requests[len(p.requests)-1].Native != nil {
			t.Fatalf("native tools given to %s: %v", id, err)
		}
	}
	for range 2 { // the first task and a later message
		if _, err = e.Respond(ctx, child.ID, "go"); err != nil {
			t.Fatal(err)
		}
		if n := p.requests[len(p.requests)-1].Native; n == nil || !slices.Equal(n.Names, []string{"Artifact", "claude.ai Gmail"}) {
			t.Fatalf("native = %+v", n)
		}
	}
	expectStored(t, e, child.ID, "go", "Publishing.", "requested", "allowed", "finished", "Published.", "go", "Publishing.", "requested", "allowed", "finished", "Published.")
	last := p.requests[len(p.requests)-1].Messages
	if !slices.ContainsFunc(last, func(m provider.Message) bool { return strings.Contains(m.Text, "native tool finished") }) {
		t.Fatalf("a later request lacks the calls: %+v", last)
	}

	discarded, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.PutState(ctx, nativeToolsKey+discarded, json.RawMessage(`["Read"]`)); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.DiscardConversation(ctx, discarded); err != nil {
		t.Fatal(err)
	}
	if raw, err := e.Store.GetState(ctx, nativeToolsKey+discarded); err != nil || len(raw) != 0 {
		t.Fatalf("a deleted conversation left its list: %s, %v", raw, err)
	}

	restarted := &Engine{Store: e.Store, Config: e.Config}
	config, err := restarted.modelConfig(ctx, child.ID)
	if err != nil || !slices.Equal(config.NativeTools, []string{"Artifact", "claude.ai Gmail"}) {
		t.Fatalf("after a restart %+v, %v", config.NativeTools, err)
	}
	// Another model runs without them; back on claude-cli they are there again.
	if err = e.SetConversationModel(ctx, child.ID, "", "alternate/child", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, child.ID, "go"); err != nil || p.requests[len(p.requests)-1].Native != nil {
		t.Fatalf("native tools on another provider: %v", err)
	}
	if err = e.SetConversationModel(ctx, child.ID, "", "claude-cli/sonnet", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, child.ID, "go"); err != nil || p.requests[len(p.requests)-1].Native == nil {
		t.Fatalf("native tools lost by a model switch: %v", err)
	}
}

// A stored tool that is refused since does not keep the others from changing.
func TestNativeToolRefusedSinceCanBeTurnedOff(t *testing.T) {
	ctx := context.Background()
	e, id := nativeEngine(t, &nativeProvider{})
	if _, err := e.Store.AppendBatchStates(ctx, id, nil, map[string]json.RawMessage{nativeToolsKey + id: json.RawMessage(`["Task","Read"]`)}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Read", "Task"} {
		if err := e.SetNativeTool(ctx, id, name, false, nil); err != nil {
			t.Fatalf("%s off: %v", name, err)
		}
	}
	if names, err := e.loadNativeTools(ctx, id); err != nil || len(names) != 0 {
		t.Fatalf("left %q, %v", names, err)
	}
	if err := e.SetNativeTool(ctx, id, "Task", true, nil); !errors.Is(err, ErrNativeTools) {
		t.Fatalf("Task on: %v", err)
	}
}
