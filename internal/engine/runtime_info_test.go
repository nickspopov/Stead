package engine

import (
	"context"
	"encoding/json"
	"github.com/nickspopov/stead/internal/provider"
	"strings"
	"testing"
)

func TestRuntimeFactsIdentifyActiveModelAndHost(t *testing.T) {
	e, id := modelHistoryEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		for _, want := range []string{"Model: openai-codex/gpt-6-astra", "not a sandbox", "runtime.info"} {
			if !strings.Contains(req.System, want) {
				t.Fatalf("missing runtime fact %q", want)
			}
		}
		return provider.Result{Text: "ok"}, nil
	}), "openai-codex", "gpt-6-astra")
	if _, err := e.Respond(context.Background(), id, "Which model? "); err != nil {
		t.Fatal(err)
	}
	raw, err := e.capability(context.Background(), id, "runtime.info", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var info RuntimeInfo
	if err = json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	if info.Provider != "openai-codex" || info.Model != "gpt-6-astra" || info.WorkingDirectory == "" || info.OS == "" || info.Conversation != id {
		t.Fatalf("incomplete info: %+v", info)
	}
}
