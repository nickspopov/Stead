package provider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBridgePinnedNodeCatalogWithoutCredentials(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is not installed; run provider npm tests to verify the pinned bridge")
	}
	script, err := filepath.Abs("../../provider/bridge.mjs")
	if err != nil {
		t.Fatal(err)
	}
	dependency := filepath.Join(filepath.Dir(script), "node_modules", "@earendil-works", "pi-ai", "package.json")
	if _, err := os.Stat(dependency); err != nil {
		t.Skip("provider dependencies absent; run npm ci --ignore-scripts in provider")
	}
	// No provider credentials, inherited environment, or auth-file argument.
	b := &Bridge{Node: node, Script: script, Env: []string{"PATH=" + os.Getenv("PATH")}}
	models, err := b.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]bool{}
	for _, model := range models {
		providers[model.Provider] = true
	}
	if len(models) == 0 || len(providers) != 3 || !providers["openai-codex"] || !providers["kimi-coding"] || !providers["anthropic"] {
		t.Fatalf("unexpected supported-provider catalog: %+v", models)
	}
	for _, thinking := range []string{"", "low", "high", "max"} {
		if err := b.ValidateModel(context.Background(), "kimi-coding", "k3", thinking); err != nil {
			t.Fatalf("supported model options rejected: %q %v", thinking, err)
		}
	}
	for _, thinking := range []string{"off", "medium", "xhigh", "unknown"} {
		if err := b.ValidateModel(context.Background(), "kimi-coding", "k3", thinking); err == nil {
			t.Fatalf("unsupported model options accepted: %q", thinking)
		}
	}
	if err := b.ValidateModel(context.Background(), "kimi-coding", "missing", ""); err == nil {
		t.Fatal("unknown model accepted")
	}
	checkedAuthorization := map[string]bool{}
	for _, selection := range models {
		if checkedAuthorization[selection.Provider] {
			continue
		}
		checkedAuthorization[selection.Provider] = true
		if err := b.ValidateAuthorization(context.Background(), selection.Provider, selection.ID, ""); err == nil || !strings.Contains(err.Error(), "auth_required") {
			t.Fatalf("missing local authorization did not fail: %s/%s %v", selection.Provider, selection.ID, err)
		}
	}
	configured := *b
	configured.Env = append(append([]string{}, b.Env...), "KIMI_API_KEY=SYNTHETIC_LOCAL_READINESS")
	if err := configured.ValidateAuthorization(context.Background(), "kimi-coding", "k3", "max"); err != nil {
		t.Fatalf("configured local Kimi readiness failed: %v", err)
	}
	if err := b.ValidateModel(context.Background(), "anthropic", "claude-sonnet-4-6", "max"); err != nil {
		t.Fatalf("Anthropic model/thinking validation failed: %v", err)
	}
	configured.Env = append(append([]string{}, b.Env...), "ANTHROPIC_API_KEY=SYNTHETIC_LOCAL_READINESS")
	if err := configured.ValidateAuthorization(context.Background(), "anthropic", "claude-sonnet-4-6", "high"); err != nil {
		t.Fatalf("configured local Anthropic readiness failed: %v", err)
	}
	configured.Env = append(append([]string{}, b.Env...), "ANTHROPIC_OAUTH_TOKEN=sk-ant-oat01-SYNTHETIC", "STEAD_ANTHROPIC_SUBSCRIPTION_EXPERIMENTAL=1")
	if err := configured.ValidateAuthorization(context.Background(), "anthropic", "claude-sonnet-4-6", "high"); err == nil || !strings.Contains(err.Error(), "auth_required") {
		t.Fatalf("removed Anthropic environment token path still accepted: %v", err)
	}
	first := models[0]
	provider, id, err := b.ResolveModel(context.Background(), first.Provider+"/"+first.ID)
	if err != nil || provider != first.Provider || id != first.ID {
		t.Fatalf("actual bridge roundtrip failed: %s/%s %v", provider, id, err)
	}
}
