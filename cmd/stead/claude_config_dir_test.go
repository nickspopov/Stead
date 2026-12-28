package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

// profileClaude answers like the claude CLI with one recorded response. It logs
// each call's CLAUDE_CONFIG_DIR and is logged in where that dir has "account".
const profileClaude = `import json, os, sys
config = os.environ.get("CLAUDE_CONFIG_DIR", "")
args = sys.argv[1:]
with open(os.path.join(os.path.dirname(os.path.abspath(sys.argv[0])), "log"), "a") as log:
    log.write(json.dumps([config, args[0]]) + "\n")
if args == ["--version"]:
    print("2.1.355 (Claude Code)"); sys.exit(0)
if args == ["auth", "status"]:
    print(json.dumps({"loggedIn": os.path.exists(os.path.join(config, "account")), "authMethod": "claude.ai", "subscriptionType": "max"})); sys.exit(0)
if not os.path.exists(os.path.join(config, "account")):
    sys.exit(1)
def emit(event):
    print(json.dumps(event), flush=True)
for line in sys.stdin:
    frame = json.loads(line)
    if frame["type"] == "control_request":
        emit({"type": "control_response", "response": {"subtype": "success", "request_id": frame["request_id"], "response": {}}})
    elif frame.get("shouldQuery") is False:
        emit({"type": "result", "subtype": "success", "is_error": False, "num_turns": 0, "usage": {"input_tokens": 0, "output_tokens": 0}})
    elif frame["type"] == "user":
        break
for line in open(FIXTURE):
    event = json.loads(line)
    if "_await" in event:
        sys.stdin.readline()
    else:
        emit(event)
sys.stdin.read()
`

// fakeProfileClaude returns the fake CLI, a logged-in personal config dir that
// the process environment names, and the config dirs of the CLI's calls so far.
func fakeProfileClaude(t *testing.T) (command, personal string, calls func() []string) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("needs STEAD_TEST_PYTHON")
	}
	fixture, _ := filepath.Abs("../../internal/provider/testdata/claude/text.jsonl")
	dir := t.TempDir()
	command, personal = filepath.Join(dir, "claude"), filepath.Join(dir, "personal")
	quoted, _ := json.Marshal(fixture)
	if err := os.WriteFile(command, []byte("#!"+python+"\n"+strings.ReplaceAll(profileClaude, "FIXTURE", string(quoted))), 0700); err != nil {
		t.Fatal(err)
	}
	claudeAccount(t, personal)
	t.Setenv("HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", personal)
	return command, personal, func() []string {
		data, err := os.ReadFile(filepath.Join(dir, "log"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var dirs []string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var call [2]string
			if json.Unmarshal([]byte(line), &call) == nil {
				dirs = append(dirs, call[0])
			}
		}
		return dirs
	}
}

func claudeAccount(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "account"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func rawJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func TestClaudeConfigDirRefusesUnusableValues(t *testing.T) {
	var c config
	if err := json.Unmarshal([]byte(`{}`), &c); err != nil {
		t.Fatal(err)
	}
	if _, claude, err := providers(c, "", nil); err != nil || claude.ConfigDir != "" {
		t.Fatalf("unset: %v", err)
	}
	for _, value := range []string{`""`, `null`, `"work"`, `"~/work"`, `"./work"`, `7`, `["/work"]`} {
		var c config
		if err := json.Unmarshal([]byte(`{"claudeConfigDir":`+value+`}`), &c); err != nil {
			t.Fatal(err)
		}
		if _, claude, err := providers(c, "", nil); claude != nil || err == nil || err.Error() != "config: claudeConfigDir must be a nonempty absolute path" {
			t.Fatalf("%s: %v", value, err)
		}
	}
}

func TestHostAgentsUseTheirOwnClaudeConfigDir(t *testing.T) {
	command, personal, calls := fakeProfileClaude(t)
	work := filepath.Join(t.TempDir(), "work")
	claudeAccount(t, work)
	plain := config{Provider: "claude-cli", Model: "haiku"}
	own, bad, null := plain, plain, plain
	own.ClaudeConfigDir, bad.ClaudeConfigDir, null.ClaudeConfigDir = rawJSON(work), rawJSON("relative-marker"), json.RawMessage("null")
	root := hostRoot(t, map[string]config{"default": plain, "sibling": plain, "work": own, "bad": bad, "null": null})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	h.config.ClaudeCommand, h.config.AgyCommand = command, filepath.Join(root, "no-agy")
	environ := os.Environ()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)
	profiles := waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool {
		for _, id := range []string{"default", "sibling", "work"} {
			if p[id].State != profileRunning {
				return false
			}
		}
		return p["bad"].State == profileFailed && p["null"].State == profileFailed
	})
	for _, id := range []string{"bad", "null"} {
		if got := profiles[id].Error; !strings.Contains(got, "claudeConfigDir") || strings.Contains(got, "relative-marker") {
			t.Fatalf("%s: %q", id, got)
		}
		if _, err := os.Stat(filepath.Join(root, "agents", id, "state.sqlite")); !os.IsNotExist(err) {
			t.Fatalf("%s opened its state: %v", id, err)
		}
	}
	for _, step := range []struct{ id, want string }{{"default", personal}, {"work", work}, {"sibling", personal}} {
		before := len(calls())
		conversation := ask(t, api, step.id, step.id+"-1", "Compute 6*7.")
		if got := history(t, filepath.Join(root, "agents", step.id), conversation); !strings.Contains(got, "assistant:6") {
			t.Fatalf("%s history: %s", step.id, got)
		}
		used := calls()[before:]
		if len(used) == 0 || slices.ContainsFunc(used, func(dir string) bool { return dir != step.want }) {
			t.Fatalf("%s used config dirs %q, want %s", step.id, used, step.want)
		}
	}
	if err = os.Remove(filepath.Join(work, "account")); err != nil {
		t.Fatal(err)
	}
	before := len(calls())
	code, _, err := api.do(ctx, http.MethodPost, "/v1/profiles/work/commands", map[string]any{"request_id": "work-login", "type": "model.set_default", "payload": map[string]any{"provider": "claude-cli", "model": "sonnet"}})
	if used := calls()[before:]; err != nil || code == http.StatusOK || len(used) == 0 || slices.Contains(used, personal) {
		t.Fatalf("logged-out work agent: %d %v, config dirs %q", code, err, used)
	}
	if !slices.Equal(environ, os.Environ()) {
		t.Fatal("the host changed its process environment")
	}
	_, listed := rawGet(t, api, "/v1/profiles")
	status, err := service.Request(ctx, root, "status")
	if err != nil || strings.Contains(listed+string(rawJSON(status)), work) {
		t.Fatalf("config dir in status (%v): %s %s", err, listed, rawJSON(status))
	}
	cancel()
	<-errc
}

func TestAuthStatusUsesTheAgentsClaudeConfigDir(t *testing.T) {
	command, personal, calls := fakeProfileClaude(t)
	work := filepath.Join(t.TempDir(), "work")
	for _, hosted := range []bool{true, false} {
		home, c := operatorHome(t)
		c.ClaudeCommand = command
		if hosted {
			root := t.TempDir()
			home = filepath.Join(root, "agents", "work")
			if err := os.MkdirAll(home, 0700); err != nil {
				t.Fatal(err)
			}
			// Only the agent's own config.json selects the directory.
			writeFileJSON(t, filepath.Join(root, "host.json"), map[string]any{"python": c.Python, "node": c.Node, "repository": c.Repository, "claudeCommand": command, "claudeConfigDir": "/not-read"})
			c = config{Provider: "claude-cli", Model: "haiku"}
		}
		for _, step := range []struct {
			value     json.RawMessage
			want, dir string
		}{
			{nil, "logged in (claude.ai, max)", personal},
			{rawJSON(work), "not logged in. To log in, run claude auth login with CLAUDE_CONFIG_DIR set", work},
			{rawJSON("work"), "Claude CLI: unavailable (config: claudeConfigDir must be", ""},
		} {
			c.ClaudeConfigDir = step.value
			operatorWriteConfig(t, home, c)
			before := len(calls())
			_, err, out, _ := operatorCall("auth", "status", "--home", home)
			used := calls()[before:]
			if err != nil || !strings.Contains(out, step.want) || strings.Contains(out, work) || (len(used) == 0) != (step.dir == "") ||
				slices.ContainsFunc(used, func(dir string) bool { return dir != step.dir }) {
				t.Fatalf("hosted %v, %s: %v, config dirs %q\n%s", hosted, step.value, err, used, out)
			}
		}
	}
}
