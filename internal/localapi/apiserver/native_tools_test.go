package apiserver

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestNativeToolsOfAConversation(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if _, err := d.client.NativeTools(ctx); apiCode(err) != localapi.CodeUnsupported {
		t.Fatalf("list without the CLI: %v", err)
	}
	d.host.Engine.OfferedTools = func(context.Context) ([]string, error) { return []string{"Artifact"}, nil }
	d.host.Engine.OfferedConnectors = func(context.Context) ([]provider.NativeConnector, error) {
		return []provider.NativeConnector{{Name: "claude.ai Notes"}, {Name: "claude.ai Mail", SignIn: true}}, nil
	}
	if got, err := d.client.NativeTools(ctx); err != nil || !reflect.DeepEqual(got.Tools, []localapi.NativeTool{{Name: "Artifact"}}) {
		t.Fatalf("tools = %+v, %v", got, err)
	}
	if got, err := d.client.NativeConnectors(ctx); err != nil || !reflect.DeepEqual(got.Tools, []localapi.NativeTool{{Name: "claude.ai Notes"}, {Name: "claude.ai Mail", SignIn: true}}) {
		t.Fatalf("connectors = %+v, %v", got, err)
	}

	created, err := d.client.CreateConversation(ctx, "create", localapi.CreateConversationPayload{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	root := created.ConversationID
	tools := func(id string) []string {
		t.Helper()
		snapshot, err := d.client.Snapshot(ctx, id, 1)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Conversation.NativeTools
	}
	if _, err = d.client.SetNativeTool(ctx, "on-api", root, "Artifact", true); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("list on an API model: %v", err)
	}
	if _, err = d.client.SetModel(ctx, "to-cli", root, "", "claude-cli/opus", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = d.client.SetNativeTool(ctx, "bad", root, "Bash(ls)", true); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("bad name: %v", err)
	}
	if _, err = d.client.SetNativeTool(ctx, "mail", root, "claude.ai Mail", true); err != nil {
		t.Fatal(err)
	}
	r, err := d.client.SetNativeTool(ctx, "set", root, "Artifact", true)
	if err != nil || r.Status != localapi.ReceiptSettled || !slices.Equal(tools(root), []string{"claude.ai Mail", "Artifact"}) {
		t.Fatalf("set = %+v, %v, tools %q", r, err, tools(root))
	}
	// A late repeat changes nothing, whatever was changed since.
	if _, err = d.client.SetNativeTool(ctx, "off", root, "Artifact", false); err != nil {
		t.Fatal(err)
	}
	if r, err = d.client.SetNativeTool(ctx, "set", root, "Artifact", true); err != nil || !r.Duplicate || !slices.Equal(tools(root), []string{"claude.ai Mail"}) {
		t.Fatalf("repeat = %+v, %v, tools %q", r, err, tools(root))
	}
	if _, err = d.client.SetNativeTool(ctx, "set", root, "Artifact", false); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("same request, other command: %v", err)
	}
	if _, err = d.client.SetNativeTool(ctx, "again", root, "Artifact", true); err != nil {
		t.Fatal(err)
	}
	// On an API model the list waits: it has no effect and is not shown.
	if _, err = d.client.SetModel(ctx, "to-api", root, "", "codex/gpt-5.5", ""); err != nil || tools(root) != nil {
		t.Fatalf("on an API model %q, %v", tools(root), err)
	}
	if _, err = d.client.SetModel(ctx, "back", root, "", "claude-cli/opus", ""); err != nil || len(tools(root)) != 2 {
		t.Fatalf("back on the CLI %q, %v", tools(root), err)
	}

	// A subagent has a list of its own, which the owner can change.
	child, err := d.host.Tasks.SpawnWithOptions(ctx, root, "worker", "child task", tasks.AgentOptions{Model: "claude-cli/opus", NativeTools: []string{"Read"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := tools(child.ID); !slices.Equal(got, []string{"Read"}) {
		t.Fatalf("child tools = %q", got)
	}
	if _, err = d.client.SetNativeTool(ctx, "child-off", child.ID, "Read", false); err != nil || len(tools(child.ID)) != 0 || len(tools(root)) != 2 {
		t.Fatalf("child %q, root %q, %v", tools(child.ID), tools(root), err)
	}
	if _, err = d.client.SetNativeTool(ctx, "nobody", "missing", "Read", true); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("missing conversation: %v", err)
	}

	// A failed receipt leaves the list as it was, so a late retry of an old
	// command cannot turn a tool on again.
	if err = d.host.Engine.SetNativeTool(ctx, root, "Read", true, map[string]json.RawMessage{"receipt": json.RawMessage("not json")}); err == nil || len(tools(root)) != 2 {
		t.Fatalf("list %q without its receipt, %v", tools(root), err)
	}
}

// The list travels with the creation: it is there before any message can be
// accepted, or the conversation is not created at all.
func TestConversationIsCreatedWithNativeTools(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	payload := localapi.CreateConversationPayload{Name: "designer", Provider: "claude-cli", Model: "opus", NativeTools: []string{"Artifact", "claude.ai Notes"}}
	created, err := d.client.CreateConversation(ctx, "create", payload)
	if err != nil || created.Status != localapi.ReceiptSettled {
		t.Fatalf("create = %+v, %v", created, err)
	}
	config, err := d.host.Engine.ConversationConfig(ctx, created.ConversationID)
	if err != nil || !slices.Equal(config.NativeTools, payload.NativeTools) {
		t.Fatalf("first run would have %q, %v", config.NativeTools, err)
	}
	if again, err := d.client.CreateConversation(ctx, "create", payload); err != nil || !again.Duplicate || again.ConversationID != created.ConversationID {
		t.Fatalf("repeat = %+v, %v", again, err)
	}
	other := payload
	other.NativeTools = []string{"Artifact"}
	if _, err = d.client.CreateConversation(ctx, "create", other); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("same request with another list: %v", err)
	}
	for request, refused := range map[string]localapi.CreateConversationPayload{
		"on-api":     {Name: "on an API model", Provider: "codex", Model: "gpt-5.5", NativeTools: []string{"Artifact"}},
		"by-default": {Name: "on the default", NativeTools: []string{"Artifact"}},
		"bad-name":   {Name: "bad name", Provider: "claude-cli", Model: "opus", NativeTools: []string{"Task"}},
	} {
		if _, err = d.client.CreateConversation(ctx, request, refused); apiCode(err) != localapi.CodeInvalidRequest {
			t.Errorf("%s: %v", request, err)
		}
	}
	list, err := d.client.Conversations(ctx, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Conversations {
		if c.ID != created.ConversationID && c.Name != "" {
			t.Errorf("a refused creation left %q", c.Name)
		}
	}
}
