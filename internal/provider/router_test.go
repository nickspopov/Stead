package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouterContextWindowOverrideReachesCatalogAndRequest(t *testing.T) {
	catalog := `{"id":"request-1","ok":true,"result":[{"provider":"openai-codex","id":"gpt-x","name":"X","contextWindow":272000,"input":["text"],"reasoning":true},{"provider":"kimi-coding","id":"k3","name":"K3","contextWindow":262144,"input":["text"],"reasoning":true}]}` + "\n"
	router := &Router{Bridge: fakeBridge(t, catalog), Claude: &ClaudeCLI{}, Agy: &Agy{Command: filepath.Join(t.TempDir(), "missing-agy")}, ContextWindows: map[string]int{"openai-codex/gpt-x": 872000}}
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

func TestRouterClaudeCLIRemovesStaleBridgeDump(t *testing.T) {
	dir := t.TempDir()
	stale := RequestDumpPath(dir, "c0ffee")
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	router := &Router{Bridge: &Bridge{DumpDir: dir}, Claude: &ClaudeCLI{Command: filepath.Join(dir, "missing-claude")}, Agy: &Agy{Command: filepath.Join(dir, "missing-agy")}}
	_, _ = router.Complete(context.Background(), Request{Provider: ClaudeCLIProvider, Model: "sonnet", Conversation: "c0ffee"})
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale bridge dump kept: %v", err)
	}
}

func TestPruneRequestDumpsDeletesOnlyOldDumps(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-8 * 24 * time.Hour)
	for name, aged := range map[string]bool{"a.json": true, "a.json.1.tmp": true, "b.json": false, "keep.txt": true} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if aged {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := PruneRequestDumps(dir, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, entry := range entries {
		left = append(left, entry.Name())
	}
	if strings.Join(left, ",") != "b.json,keep.txt" {
		t.Fatalf("left %v", left)
	}
}
