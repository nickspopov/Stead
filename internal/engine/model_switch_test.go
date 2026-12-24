package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func modelSwitchEngine(t *testing.T, p provider.Client) *Engine {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	thinking := map[string][]string{"kimi-coding/k3": {"", "high", "max"}, "openai-codex/gpt-6-astra": {"", "high", "xhigh"}}
	e := &Engine{Store: db, Provider: p, Config: Config{Provider: "kimi-coding", Model: "k3", Thinking: "high"},
		ResolveModel: func(_ context.Context, selector string) (string, string, error) {
			if _, ok := thinking[selector]; !ok {
				return "", "", errors.New("model is not in the pinned provider catalog")
			}
			providerName, model, _ := strings.Cut(selector, "/")
			return providerName, model, nil
		},
		ValidateModel: func(_ context.Context, providerName, model, level string) error {
			for _, allowed := range thinking[providerName+"/"+model] {
				if allowed == level {
					return nil
				}
			}
			return errors.New("unsupported thinking")
		},
	}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	return e
}

func assertConversationModel(t *testing.T, e *Engine, id, wantProvider, wantModel, wantThinking string) {
	t.Helper()
	p, m, level, err := e.ConversationModel(context.Background(), id)
	if err != nil || p != wantProvider || m != wantModel || level != wantThinking {
		t.Fatalf("model = %s/%s %q %v, want %s/%s %q", p, m, level, err, wantProvider, wantModel, wantThinking)
	}
}

func TestSetConversationModelAppliesToNextRunWithHistory(t *testing.T) {
	ctx := context.Background()
	var requests []provider.Request
	e := modelSwitchEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		requests = append(requests, req)
		return provider.Result{Text: "answer " + req.Model}, nil
	}))
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", "xhigh"); err != nil {
		t.Fatal(err)
	}
	assertConversationModel(t, e, id, "openai-codex", "gpt-6-astra", "xhigh")
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	last := requests[len(requests)-1]
	if last.Provider != "openai-codex" || last.Model != "gpt-6-astra" || last.Thinking != "xhigh" {
		t.Fatalf("next run used %+v", last)
	}
	if len(last.Messages) != 3 || last.Messages[0].Text != "first" || last.Messages[1].Text != "answer k3" || last.Messages[2].Text != "second" {
		t.Fatalf("history not carried across switch: %+v", last.Messages)
	}

	for name, args := range map[string][4]string{
		"kept thinking unsupported": {id, "kimi-coding", "k3", ""},
		"unknown model":             {id, "", "kimi-coding/missing", ""},
		"provider plus selector":    {id, "kimi-coding", "kimi-coding/k3", ""},
		"unknown conversation":      {"missing", "", "kimi-coding/k3", "high"},
	} {
		if err = e.SetConversationModel(ctx, args[0], args[1], args[2], args[3]); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	assertConversationModel(t, e, id, "openai-codex", "gpt-6-astra", "xhigh")
	if err = e.SetConversationModel(ctx, id, "kimi-coding", "k3", "max"); err != nil {
		t.Fatal(err)
	}
	assertConversationModel(t, e, id, "kimi-coding", "k3", "max")
}

func TestSetConversationModelPreservesChildWorkingDirectory(t *testing.T) {
	ctx := context.Background()
	e := modelSwitchEngine(t, reviewProvider(nil))
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.PutState(ctx, "model/"+id, json.RawMessage(`{"provider":"kimi-coding","model":"k3","thinking":"high","working_directory":"/work"}`)); err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", ""); err != nil {
		t.Fatal(err)
	}
	raw, err := e.Store.GetState(ctx, "model/"+id)
	if err != nil {
		t.Fatal(err)
	}
	var options tasks.AgentOptions
	if err = json.Unmarshal(raw, &options); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(options, tasks.AgentOptions{Provider: "openai-codex", Model: "gpt-6-astra", Thinking: "high", WorkingDirectory: "/work"}) {
		t.Fatalf("stored %+v", options)
	}
}

func TestSetConversationModelUpdatesManagedRoot(t *testing.T) {
	ctx := context.Background()
	e := modelSwitchEngine(t, reviewProvider(nil))
	if err := e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	root, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "root", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, root.ID, "", "openai-codex/gpt-6-astra", "xhigh"); err != nil {
		t.Fatal(err)
	}
	assertConversationModel(t, e, root.ID, "openai-codex", "gpt-6-astra", "xhigh")
	item, err := e.Sessions.Get(ctx, root.ID)
	if err != nil || item.Provider != "openai-codex" || item.Model != "gpt-6-astra" || item.Thinking != "xhigh" || item.CWD != root.CWD || item.Name != "root" {
		t.Fatalf("catalog entry %+v %v", item, err)
	}
	if raw, err := e.Store.GetState(ctx, "model/"+root.ID); err != nil || raw != nil {
		t.Fatalf("managed root wrote unmanaged state: %s %v", raw, err)
	}
}
