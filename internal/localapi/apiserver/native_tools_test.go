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
	if _, err = d.client.SetNativeTools(ctx, "on-api", root, []string{"Artifact"}); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("list on an API model: %v", err)
	}
	if _, err = d.client.SetModel(ctx, "to-cli", root, "", "claude-cli/opus", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = d.client.SetNativeTools(ctx, "bad", root, []string{"Bash(ls)"}); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("bad name: %v", err)
	}
	r, err := d.client.SetNativeTools(ctx, "set", root, []string{"Artifact", "claude.ai Mail", "Artifact"})
	if err != nil || r.Status != localapi.ReceiptSettled || !slices.Equal(tools(root), []string{"Artifact", "claude.ai Mail"}) {
		t.Fatalf("set = %+v, %v, tools %q", r, err, tools(root))
	}
	if r, err = d.client.SetNativeTools(ctx, "set", root, []string{"Artifact", "claude.ai Mail", "Artifact"}); err != nil || !r.Duplicate {
		t.Fatalf("repeat = %+v, %v", r, err)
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
	if _, err = d.client.SetNativeTools(ctx, "child-off", child.ID, []string{}); err != nil || len(tools(child.ID)) != 0 || len(tools(root)) != 2 {
		t.Fatalf("child %q, root %q, %v", tools(child.ID), tools(root), err)
	}
	if _, err = d.client.SetNativeTools(ctx, "nobody", "missing", []string{}); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("missing conversation: %v", err)
	}

	// A failed receipt leaves the list as it was, so a late retry of an old
	// command cannot turn a tool on again.
	if err = d.host.Engine.SetNativeTools(ctx, root, []string{"Read"}, map[string]json.RawMessage{"receipt": json.RawMessage("not json")}); err == nil || len(tools(root)) != 2 {
		t.Fatalf("list %q without its receipt, %v", tools(root), err)
	}
}
