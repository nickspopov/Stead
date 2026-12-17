package apiserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
)

// A provider that keeps its own context is reported as unbounded; an ordinary
// conversation omits the field.
func TestContextRouteReportsProviderManagedContext(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	d.host.Engine.Models = append(d.host.Engine.Models, provider.Model{Provider: "openai-codex", ID: "owned-model", ContextWindow: 30000, Input: []string{"text"}, OwnsContext: true})
	if err := d.host.Engine.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	ordinary := createLocal(t, d, "ctx-ordinary", "")
	owned := createLocal(t, d, "ctx-owned", "")
	if err := d.host.Engine.SetConversationModel(ctx, owned, "", "openai-codex/owned-model", ""); err != nil {
		t.Fatal(err)
	}
	state, err := d.client.Context(ctx, owned)
	if err != nil || !state.Budget.Unbounded {
		t.Fatalf("owned context budget %+v err=%v", state.Budget, err)
	}
	if state, err = d.client.Context(ctx, ordinary); err != nil || state.Budget.Unbounded {
		t.Fatalf("ordinary context budget %+v err=%v", state.Budget, err)
	}
	response, body := getWithHeaders(t, d, "/v1/profiles/default/conversations/"+ordinary+"/context")
	if response.StatusCode != http.StatusOK || strings.Contains(string(body), "unbounded") {
		t.Fatalf("ordinary context %d %s", response.StatusCode, body)
	}
	response, body = getWithHeaders(t, d, "/v1/profiles/default/conversations/"+owned+"/context")
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `"unbounded":true`) {
		t.Fatalf("owned context %d %s", response.StatusCode, body)
	}
}
