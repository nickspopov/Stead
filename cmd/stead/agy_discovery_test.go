package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

// discoveryCell runs code in a fresh daemon whose agy is the fake CLI in the
// given scenario, and returns the cell's variable "out" and the number of agy
// processes started before the cell. It stops the daemon once the conversation
// holds a message with the text wait.
func discoveryCell(t *testing.T, scenario, code, wait string) (out map[string]json.RawMessage, before int) {
	t.Helper()
	home, c := daemonHome(t, false)
	script, err := os.ReadFile("../../internal/provider/testdata/agy/fake_agy.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c.AgyCommand = filepath.Join(dir, "agy")
	log, result := filepath.Join(dir, "log.jsonl"), filepath.Join(dir, "out.json")
	if scenario != "absent" {
		env := fmt.Sprintf("#!%s\nimport os\nos.environ.update(FAKE_AGY_LOG=%q, FAKE_AGY_SCENARIO=%q)\n", c.Python, log, scenario)
		if err = os.WriteFile(c.AgyCommand, append([]byte(env), script...), 0700); err != nil {
			t.Fatal(err)
		}
	}
	errc := make(chan error, 1)
	go func() { errc <- runtimeCommand("daemon", home, c, "", "") }()
	waitRunning(t, home, errc)
	defer func() {
		if _, err := service.Request(context.Background(), home, "stop"); err != nil {
			t.Error(err)
		}
		if err := <-errc; err != nil {
			t.Error(err)
		}
	}()
	api, ctx := newAPIClient(t, home), context.Background()
	if code, models, err := api.do(ctx, http.MethodGet, "/v1/models", nil); err != nil || code != http.StatusOK {
		t.Fatalf("models %d %v %v", code, models, err)
	}
	_, created, err := api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "create", "type": "conversation.create", "payload": map[string]any{"name": "discovery", "cwd": home}})
	if err != nil {
		t.Fatal(err)
	}
	started, _ := os.ReadFile(log)
	text := fmt.Sprintf("py:import json, stead, traceback\nout = {}\ntry:\n    exec(%q)\nexcept Exception:\n    out['error'] = traceback.format_exc()\nopen(%q, 'w').write(json.dumps(out))", code, result)
	if _, _, err = api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "cell", "type": "input.submit", "conversation_id": created["conversation_id"], "payload": map[string]any{"text": text, "mode": "follow_up"}}); err != nil {
		t.Fatal(err)
	}
	receipt := api.waitWork(t, "cell")
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatalf("%v; receipt %v", err, receipt)
	}
	if err = json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out["error"] != nil {
		t.Fatalf("cell: %s", out["error"])
	}
	db, err := store.OpenReadOnly(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		history, err := db.Messages(ctx, created["conversation_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(history, func(m store.Message) bool { return strings.Contains(m.Text, wait) }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no message with %q in %+v", wait, history)
		}
	}
	return out, strings.Count(string(started), `"kind": "pid"`)
}

func TestFreshAgentFindsAndSpawnsAgyModel(t *testing.T) {
	out, before := discoveryCell(t, "text", `
model = stead.models.search(query="neon")[0]
out["model"] = model
stead.agents.spawn(name="child", prompt="ping", model=model["provider"] + "/" + model["id"], thinking=model["thinkingLevels"][0])`, "pong")
	if before != 0 {
		t.Fatalf("startup and GET /v1/models started agy %d times", before)
	}
	var model struct {
		Provider, ID   string
		ThinkingLevels []string
	}
	if err := json.Unmarshal(out["model"], &model); err != nil {
		t.Fatal(err)
	}
	if model.Provider != "agy" || model.ID != "gemini-4-neon" || !slices.Equal(model.ThinkingLevels, []string{"low", "medium", "high"}) {
		t.Fatalf("model = %s", out["model"])
	}
}

func TestFreshAgentListsModels(t *testing.T) {
	for scenario, want := range map[string]string{
		"text":      "fake/echo agy/gemini-4-neon agy/gemini-pro-orchestrator agy/claude-sonnet-5-5",
		"loggedout": "fake/echo",
		"absent":    "fake/echo",
	} {
		t.Run(scenario, func(t *testing.T) {
			out, _ := discoveryCell(t, scenario, `
out["list"] = " ".join(m["provider"] + "/" + m["id"] for m in stead.models.list() if m["provider"] != "claude-cli")
try:
    out["miss"] = stead.models.search(query="no such model")
except Exception as e:
    out["miss"] = str(e)`, "")
			if got := string(out["list"]); got != `"`+want+`"` {
				t.Fatalf("list = %s", got)
			}
			miss := string(out["miss"])
			if scenario == "loggedout" {
				if !strings.Contains(miss, "agy_logged_out") || strings.Contains(miss, "Authentication required") {
					t.Fatalf("miss = %s", miss)
				}
			} else if miss != "[]" {
				t.Fatalf("miss = %s", miss)
			}
		})
	}
}
