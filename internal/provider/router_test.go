package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRouterContextWindowOverrideReachesCatalogAndRequest(t *testing.T) {
	catalog := `{"id":"request-1","ok":true,"result":[{"provider":"openai-codex","id":"gpt-x","name":"X","contextWindow":272000,"input":["text"],"reasoning":true},{"provider":"kimi-coding","id":"k3","name":"K3","contextWindow":262144,"input":["text"],"reasoning":true}]}` + "\n"
	router := &Router{Bridge: fakeBridge(t, catalog), Claude: &ClaudeCLI{}, ContextWindows: map[string]int{"openai-codex/gpt-x": 872000}}
	models, err := router.Models(context.Background())
	if err != nil || models[0].ContextWindow != 872000 || models[1].ContextWindow != 262144 {
		t.Fatalf("models=%+v err=%v", models, err)
	}

	capture := filepath.Join(t.TempDir(), "capture.json")
	done := `{"id":"request-1","ok":true,"result":{"text":"ok","toolCalls":[]}}` + "\n"
	router.Bridge = fakeBridge(t, done, "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	for _, tc := range []struct {
		model string
		want  any
	}{{"gpt-x", float64(872000)}, {"other", nil}} {
		req := requestFixture()
		req.Provider, req.Model = "openai-codex", tc.model
		if _, err = router.Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		var seen struct{ Request map[string]any }
		if err = json.Unmarshal(raw, &seen); err != nil || seen.Request["contextWindow"] != tc.want {
			t.Fatalf("%s: contextWindow=%v err=%v", tc.model, seen.Request["contextWindow"], err)
		}
	}
}
