package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/profiles"
	"github.com/nickspopov/stead/internal/service"
)

// agentRoot is an isolated root (STEAD_ROOT) with an initialised default profile.
func agentRoot(t *testing.T) string {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("STEAD_ROOT", root)
	t.Setenv("STEAD_AGENT", "")
	t.Cleanup(func() { selectedAgent, homeGiven = "", false })
	home := profiles.Home(root, "default")
	if err := os.MkdirAll(filepath.Join(home, "memory"), 0700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"provider":"fake","model":"echo","thinking":"high"}`), 0600)
	mem, _ := memory.Open(filepath.Join(home, "memory"))
	if err := mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(context.Background(), "human.md", "# Human\n\nThe owner likes tea.\n", "facts"); err != nil {
		t.Fatal(err)
	}
	return root
}

func runAgent(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := agentCommand(args, &out); err != nil {
		t.Fatalf("stead agent %v: %v", args, err)
	}
	return out.String()
}

func TestAgentCommandsOnFilesWithoutHost(t *testing.T) {
	root := agentRoot(t)
	t.Setenv("STEAD_HOME", "")
	ctx := context.Background()
	runAgent(t, "create", "Kira", "--role", "research")
	kira := profiles.Home(root, "kira")
	var c map[string]any
	data, _ := os.ReadFile(filepath.Join(kira, "config.json"))
	json.Unmarshal(data, &c)
	if c["name"] != "Kira" || c["provider"] != "fake" || c["model"] != "echo" || c["taskWorkers"] != float64(4) {
		t.Fatalf("config: %v", c)
	}
	mem, _ := memory.Open(filepath.Join(kira, "memory"))
	persona, _ := mem.Read(ctx, "persona.md")
	human, _ := mem.Read(ctx, "human.md")
	if !strings.Contains(persona, "I am Kira, the owner's agent. Role: research") || !strings.Contains(human, "likes tea") {
		t.Fatalf("seed: %q %q", persona, human)
	}
	for _, name := range []string{"state.sqlite", "slack.sqlite", "auth"} {
		if _, err := os.Stat(filepath.Join(kira, name)); err == nil {
			t.Fatalf("create copied %s", name)
		}
	}
	runAgent(t, "create", "Blank Slate", "--copy", "", "--model", "other/m")
	mem, _ = memory.Open(filepath.Join(profiles.Home(root, "blank-slate"), "memory"))
	if human, _ = mem.Read(ctx, "human.md"); strings.Contains(human, "tea") {
		t.Fatal("--copy \"\" still copied human.md")
	}
	if err := agentCommand([]string{"create", "Kira"}, io.Discard); err == nil {
		t.Fatal("duplicate id accepted")
	}

	runAgent(t, "rename", "kira", "Kira Two")
	data, _ = os.ReadFile(filepath.Join(kira, "config.json"))
	if !strings.Contains(string(data), `"Kira Two"`) || !strings.Contains(string(data), `"taskWorkers": 4`) {
		t.Fatalf("rename: %s", data)
	}
	runAgent(t, "stop", "kira")
	if status, err := service.ReadStatus(kira); err != nil || status.Intent != "stopped" {
		t.Fatalf("stop intent: %+v %v", status, err)
	}
	list := runAgent(t, "list")
	if !strings.Contains(list, "host not running") || !regexpLine(list, `\*\s+default\s+Stead\s+not running\s+fake/echo`) || !regexpLine(list, `kira\s+Kira Two\s+stopped`) {
		t.Fatalf("list:\n%s", list)
	}
	runAgent(t, "start", "kira")
	if status, _ := service.ReadStatus(kira); status.Intent != "running" {
		t.Fatalf("start intent: %+v", status)
	}

	runAgent(t, "switch", "kira")
	if got := defaultHome(); got != kira {
		t.Fatalf("current-agent home %s", got)
	}
	var status bytes.Buffer
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{}`), 0600)
	if err := statusCommand(nil, &status); err != nil || !regexpLine(status.String(), `\*\s+kira\s+Kira Two`) || !strings.Contains(status.String(), "Host: never started") {
		t.Fatalf("root status: %v\n%s", err, status.String())
	}

	owner, err := service.Acquire(kira)
	if err != nil {
		t.Fatal(err)
	}
	if err = agentCommand([]string{"delete", "kira"}, io.Discard); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("delete of an owned profile: %v", err)
	}
	owner.Close()
	if err = agentCommand([]string{"delete", "default"}, io.Discard); err == nil {
		t.Fatal("default deleted")
	}
	if out := runAgent(t, "delete", "kira"); !strings.Contains(out, filepath.Join(root, "archive", "kira-")) {
		t.Fatalf("delete: %s", out)
	}
	if _, err = os.Stat(kira); !os.IsNotExist(err) {
		t.Fatalf("kira still at %s", kira)
	}
	if _, err = os.Stat(filepath.Join(root, "current-agent")); !os.IsNotExist(err) || defaultHome() != profiles.Home(root, "default") {
		t.Fatal("current-agent still names the archived agent")
	}
}

func TestAgentResolutionOrder(t *testing.T) {
	root := agentRoot(t)
	for _, id := range []string{"kira", "nova", "sole"} {
		if _, err := profiles.Create(context.Background(), root, profiles.CreateOptions{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(root, "current-agent"), []byte("sole\n"), 0600)
	explicit := filepath.Join(t.TempDir(), "explicit")
	resolve := func(env map[string]string, args ...string) (string, []string, error) {
		for k, v := range env {
			t.Setenv(k, v)
		}
		rest, err := selectAgent(args)
		return defaultHome(), rest, err
	}
	home, rest, err := resolve(map[string]string{"STEAD_AGENT": "nova", "STEAD_HOME": explicit}, "set", "--agent=kira", "--json")
	if err != nil || home != profiles.Home(root, "kira") || strings.Join(rest, " ") != "set --json" {
		t.Fatalf("flag: %s %v %v", home, rest, err)
	}
	if home, _, _ = resolve(nil, "--agent", "kira"); home != profiles.Home(root, "kira") {
		t.Fatalf("flag with separate value: %s", home)
	}
	if home, _, _ = resolve(nil); home != profiles.Home(root, "nova") {
		t.Fatalf("STEAD_AGENT: %s", home)
	}
	if home, _, _ = resolve(map[string]string{"STEAD_AGENT": ""}); home != explicit {
		t.Fatalf("STEAD_HOME: %s", home)
	}
	if home, _, _ = resolve(map[string]string{"STEAD_HOME": ""}); home != profiles.Home(root, "sole") {
		t.Fatalf("current-agent: %s", home)
	}
	os.Remove(filepath.Join(root, "current-agent"))
	if home, _, _ = resolve(nil); home != profiles.Home(root, "default") {
		t.Fatalf("default: %s", home)
	}
	if _, _, err = resolve(nil, "--agent", "kira", "--home", explicit); err == nil {
		t.Fatal("--agent with --home accepted")
	}
	if _, _, err = resolve(nil, "--agent", "ghost"); err == nil || !strings.Contains(err.Error(), `agent "ghost" not found`) {
		t.Fatalf("unknown agent: %v", err)
	}
	if _, _, err = resolve(map[string]string{"STEAD_AGENT": "nova"}, "--home", explicit); err != nil || selectedAgent != "" {
		t.Fatalf("--home must win over STEAD_AGENT: %q %v", selectedAgent, err)
	}
	// A flag value is never read as --agent or --home.
	home, rest, err = resolve(map[string]string{"STEAD_AGENT": ""}, "--message", "--agent", "--conversation", "--home")
	if err != nil || homeGiven || home != profiles.Home(root, "default") || strings.Join(rest, " ") != "--message --agent --conversation --home" {
		t.Fatalf("flag values: %s %v %v %v", home, rest, homeGiven, err)
	}
}

// fakeHost serves the root socket like stead host and records lifecycle requests.
type fakeHost struct {
	mu       sync.Mutex
	requests []string
}

func (f *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/profiles":
		json.NewEncoder(w).Encode(localapi.ProfileList{Profiles: []localapi.Profile{{ID: "default", Name: "Stead", State: "running", Model: "fake/echo"},
			{ID: "kira", Name: "Kira", State: "running", Model: "fake/echo", Slack: &localapi.ProfileSlack{Configured: true, Connected: true}}}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/profiles":
		json.NewEncoder(w).Encode(localapi.Profile{ID: "nova", Name: "Nova", State: "starting"})
	case r.Method == http.MethodDelete:
		json.NewEncoder(w).Encode(map[string]string{"id": "kira", "archive": "kira-20261129T224600Z"})
	default:
		w.Write([]byte(`{}`))
	}
}

func TestAgentCommandsGoThroughTheHostAPI(t *testing.T) {
	root := agentRoot(t)
	if _, err := profiles.Create(context.Background(), root, profiles.CreateOptions{ID: "kira", Name: "Kira"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{}`), 0600)
	owner, err := service.Acquire(root)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	fake := &fakeHost{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err = owner.StartControl(ctx, service.Controls{Stop: cancel, Restart: cancel, ConnContext: localapi.ConnContext, API: fake,
		Status: func(context.Context) (any, error) { return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	if out := runAgent(t, "create", "Nova", "--role", "ops"); !strings.Contains(out, "Created agent nova") || strings.Contains(out, "not running") {
		t.Fatalf("create: %s", out)
	}
	if _, err = os.Stat(profiles.Home(root, "nova")); err == nil {
		t.Fatal("create with the host up wrote files itself")
	}
	runAgent(t, "create", "N2", "--id", "n2", "--from", "kira", "--copy", "", "--model", "p/m")
	runAgent(t, "rename", "kira", "Kira Two")
	runAgent(t, "stop", "kira")
	runAgent(t, "start", "kira")
	if err = serviceCommand("restart", profiles.Home(root, "kira"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if out := runAgent(t, "delete", "kira"); !strings.Contains(out, filepath.Join(root, "archive", "kira-20261129T224600Z")) {
		t.Fatalf("delete: %s", out)
	}
	if out := runAgent(t, "list"); !strings.Contains(out, "host running") || !regexpLine(out, `kira\s+Kira\s+running\s+fake/echo\s+connected`) {
		t.Fatalf("list: %s", out)
	}
	var status bytes.Buffer
	t.Setenv("STEAD_HOME", "")
	if err = statusCommand(nil, &status); err != nil || !strings.Contains(status.String(), "Host: running") || !strings.Contains(status.String(), "Daemon API: reachable") {
		t.Fatalf("root status: %v\n%s", err, status.String())
	}
	fake.mu.Lock()
	got := strings.Join(fake.requests, "\n")
	fake.mu.Unlock()
	for _, want := range []string{
		`POST /v1/profiles {"name":"Nova","role":"ops"}`,
		`POST /v1/profiles {"copy":[],"from":"kira","id":"n2","model":"p/m","name":"N2"}`,
		`PATCH /v1/profiles/kira {"name":"Kira Two"}`,
		`POST /v1/profiles/kira/stop {}`,
		`POST /v1/profiles/kira/start {}`,
		`POST /v1/profiles/kira/restart {}`,
		`DELETE /v1/profiles/kira `,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing request %q in:\n%s", want, got)
		}
	}
}

func regexpLine(text, pattern string) bool {
	return regexp.MustCompile(`(?m)` + pattern).MatchString(text)
}

func TestHostedAgentStatusAndModelUseTheRootHost(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Provider: "fake", Model: "echo"}, "kira": {Provider: "fake", Model: "echo", Thinking: "low"}})
	t.Setenv("STEAD_ROOT", root)
	t.Setenv("STEAD_AGENT", "")
	t.Cleanup(func() { selectedAgent, homeGiven = "", false })
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	waitProfiles(t, newAPIClient(t, root), errc, func(p map[string]localapi.Profile) bool {
		return p["default"].State == profileRunning && p["kira"].State == profileRunning
	})
	kira := profiles.Home(root, "kira")
	rest, err := selectAgent([]string{"--agent", "kira"})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--home", kira}, rest} {
		var out bytes.Buffer
		if err = statusCommand(args, &out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Home: " + kira, "Agent state: running", "Daemon API: reachable through the host", "Default model: fake/echo (thinking low)"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("status %v: missing %q in:\n%s", args, want, out.String())
			}
		}
	}
	var out bytes.Buffer
	if err = modelCommandIO(ctx, []string{"--home", kira}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "fake/echo (thinking low)") {
		t.Fatalf("hosted model show: %v %s", err, out.String())
	}
	selectedAgent = ""
	t.Setenv("STEAD_HOME", "")
	out.Reset()
	if err = statusCommand(nil, &out); err != nil || !strings.Contains(out.String(), "Host: running") || !regexpLine(out.String(), `\*\s+default\s+Stead\s+running`) || !regexpLine(out.String(), `kira\s+Kira\s+running`) {
		t.Fatalf("root summary: %v\n%s", err, out.String())
	}
	cancel()
	<-errc
}
