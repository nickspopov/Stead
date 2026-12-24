package engine

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/tasks"
)

// nativeProvider publishes one artifact by itself and answers.
type nativeProvider struct{ requests []provider.Request }

func (p *nativeProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.requests = append(p.requests, r)
	if r.Native != nil {
		for _, m := range []provider.Message{{Role: "assistant", Text: "Publishing."}, {Role: "user", Text: "[host context] native tool started: {}"}, {Role: "user", Text: "[host context] native tool finished: {}"}} {
			if err := r.Native.Record(m); err != nil {
				return provider.Result{}, err
			}
		}
		r.Native.Used(provider.Usage{Input: 7, Output: 3})
	}
	return provider.Result{Text: "Published.", Usage: &provider.Usage{Input: 2, Output: 1}}, nil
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
	messages, err := e.Store.Messages(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range messages[:5] {
		got = append(got, m.Role+"/"+m.Source.Kind+"/"+m.Source.Event)
	}
	if want := []string{"user/host/native-tool", "user/host/native-tool", "assistant/assistant/"}; !slices.Equal(got[2:], want) || got[1] != "assistant/assistant/" || messages[4].Text != "Published." {
		t.Fatalf("history = %q", got)
	}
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
