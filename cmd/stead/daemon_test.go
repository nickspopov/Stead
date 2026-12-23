package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

// daemonHome is an isolated initialized home using the deterministic bridge.
func daemonHome(t *testing.T, slack bool) (string, config) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	node, err := exec.LookPath("node")
	if python == "" || err != nil {
		t.Skip("daemon tests need STEAD_TEST_PYTHON and node")
	}
	repo, _ := filepath.Abs("../..")
	bridge, _ := filepath.Abs("testdata/fake-bridge.mjs")
	// Short path: the control socket lives under /tmp regardless of home length.
	home, err := os.MkdirTemp("", "stead-daemon-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	home, _ = filepath.EvalSymlinks(home)
	c := config{Provider: "fake", Model: "echo", Python: python, Node: node, Repository: repo, BridgeScript: bridge}
	if slack {
		c.OwnerUserID, c.WorkspaceID = "U1", "T1"
	}
	data, _ := json.Marshal(c)
	if err = os.WriteFile(filepath.Join(home, "config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return home, c
}

type apiClient struct {
	client *http.Client
	socket string
}

func newAPIClient(t *testing.T, home string) *apiClient {
	socket, err := service.SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	return &apiClient{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}, socket}
}

func (a *apiClient) do(ctx context.Context, method, path string, body any) (int, map[string]any, error) {
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out := map[string]any{}
	err = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out, err
}

func waitRunning(t *testing.T, home string, errc chan error) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errc:
			t.Fatalf("daemon exited early: %v", err)
		default:
		}
		if status, err := service.Request(context.Background(), home, "status"); err == nil && status.State == "running" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon never became ready")
}

func (a *apiClient) waitWork(t *testing.T, request string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		code, receipt, err := a.do(context.Background(), http.MethodGet, "/v1/profiles/default/commands/"+request, nil)
		if err == nil && code == http.StatusOK {
			switch receipt["work_status"] {
			case "completed":
				return receipt
			case "failed", "cancelled", "interrupted":
				t.Fatalf("work %s: %v", request, receipt)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("work %s never completed", request)
	return nil
}

func TestDaemonOwnsRuntimeIndependentOfClients(t *testing.T) {
	home, c := daemonHome(t, false)
	errc := make(chan error, 1)
	go func() { errc <- runtimeCommand("daemon", home, c, "", "") }()
	waitRunning(t, home, errc)
	if err := runtimeCommand("daemon", home, c, "", ""); !errors.Is(err, service.ErrOwned) {
		t.Fatalf("second owner: %v", err)
	}
	api := newAPIClient(t, home)
	ctx := context.Background()
	code, created, err := api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "create-1", "type": "conversation.create", "payload": map[string]any{"name": "daemon test", "cwd": home}})
	if err != nil || code != http.StatusOK {
		t.Fatalf("create %d %v %v", code, created, err)
	}
	conversation, _ := created["conversation_id"].(string)
	// A client that disconnects right after admission: the run continues.
	client, closeClient := context.WithCancel(ctx)
	code, receipt, err := api.do(client, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "input-1", "type": "input.submit", "conversation_id": conversation, "payload": map[string]any{"text": "sleep:1 hello", "mode": "follow_up"}})
	closeClient()
	api.client.CloseIdleConnections()
	if err != nil || code != http.StatusAccepted || receipt["work_id"] == "" {
		t.Fatalf("input %d %v %v", code, receipt, err)
	}
	api.waitWork(t, "input-1")
	if _, _, err = api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "input-2", "type": "input.submit", "conversation_id": conversation, "payload": map[string]any{"text": "py:print(6*7)", "mode": "follow_up"}}); err != nil {
		t.Fatal(err)
	}
	api.waitWork(t, "input-2")
	db, err := store.OpenReadOnly(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := db.Messages(ctx, conversation)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range history {
		texts = append(texts, m.Role+":"+m.Text)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "assistant:echo sleep:1 hello") || !strings.Contains(joined, "assistant:cell result") || !strings.Contains(joined, `42\n`) {
		t.Fatalf("history:\n%s", joined)
	}
	if _, err = service.Request(ctx, home, "stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-errc:
		if err != nil {
			t.Fatalf("intentional stop: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if err = runtimeCommand("daemon", home, c, "", ""); err == nil || !strings.Contains(err.Error(), "intentionally stopped") {
		t.Fatalf("stopped intent not preserved: %v", err)
	}
}

func TestSlackCommandComposesDaemonWithSlackTransport(t *testing.T) {
	home, c := daemonHome(t, true)
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-fake")
	t.Setenv("SLACK_APP_TOKEN", "xapp-fake")
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &daemonRuntime{command: "slack", home: home, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(ctx); err != nil {
		t.Fatal(err)
	}
	if d.slack == nil || d.host.SlackDeliver == nil || d.host.SlackFile == nil || d.host.SlackStop == nil || d.engine.SendFile == nil {
		t.Fatal("Slack transport not wired")
	}
	if want := filepath.Join(home, "artifacts"); d.engine.Config.ArtifactDirectory != want || d.slack.ArtifactDir() != want {
		t.Fatalf("artifact directory %q / %q", d.engine.Config.ArtifactDirectory, d.slack.ArtifactDir())
	}
	// Starting controls, scheduler and API must not need the Slack network.
	if err = d.start(ctx, cancel); err != nil {
		t.Fatal(err)
	}
	status, err := service.Request(ctx, home, "status")
	if err != nil || fmt.Sprint(status.Details) == "" {
		t.Fatalf("status %+v %v", status, err)
	}
	code, info, err := newAPIClient(t, home).do(ctx, http.MethodGet, "/v1/info", nil)
	if err != nil || code != http.StatusOK || info["slack_enabled"] != true {
		t.Fatalf("info %d %v %v", code, info, err)
	}
}

func TestChatCommandKeepsConsoleDelivery(t *testing.T) {
	home, c := daemonHome(t, false)
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	d := &daemonRuntime{command: "chat", home: home, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.engine.SendFile != nil || d.engine.Config.ArtifactDirectory != "" || d.slack != nil {
		t.Fatal("chat must keep its embedded console behavior")
	}
}

// The other agents and logins of a root stay out of boards' reach also when one
// of its agents runs without stead host.
func TestComposeKeepsItsRootFromBoards(t *testing.T) {
	home, c := daemonHome(t, false)
	root := t.TempDir()
	hosted := filepath.Join(root, "agents", "default")
	if err := os.MkdirAll(filepath.Dir(hosted), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(home, hosted); err != nil {
		t.Fatal(err)
	}
	writeFileJSON(t, filepath.Join(root, "host.json"), hostConfig{})
	owner, err := service.Acquire(hosted)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	d := &daemonRuntime{command: "chat", home: hosted, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(d.engine.Config.SteadDirs, root) {
		t.Fatalf("root %s is not protected: %v", root, d.engine.Config.SteadDirs)
	}
}

func TestComposeContextWindowsOverrideCatalogAndRejectInvalid(t *testing.T) {
	for _, bad := range []map[string]int{{"fake/echo": 0}, {"echo": 5000}, {"/echo": 5000}, {"fake/": 5000}} {
		home, c := daemonHome(t, false)
		c.ContextWindows = bad
		owner, err := service.Acquire(home)
		if err != nil {
			t.Fatal(err)
		}
		d := &daemonRuntime{command: "chat", home: home, config: c, owner: owner}
		if err = d.compose(context.Background()); err == nil || !strings.Contains(err.Error(), "contextWindows") {
			t.Fatalf("%v accepted: %v", bad, err)
		}
		d.Close()
		owner.Close()
	}
	home, c := daemonHome(t, false)
	c.ContextWindows = map[string]int{"fake/echo": 5000}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	d := &daemonRuntime{command: "chat", home: home, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if catalog := d.engine.Catalog(); catalog[0].ID != "echo" || catalog[0].ContextWindow != 5000 {
		t.Fatalf("models=%+v", catalog)
	}
}

func TestComposeShellEnvValidationAndWiring(t *testing.T) {
	for _, bad := range []map[string]string{{"": "1"}, {"A=B": "1"}, {"A B": "1"}, {"OK": "x\x00y"}} {
		home, c := daemonHome(t, false)
		c.ShellEnv = bad
		owner, err := service.Acquire(home)
		if err != nil {
			t.Fatal(err)
		}
		d := &daemonRuntime{command: "chat", home: home, config: c, owner: owner}
		if err = d.compose(context.Background()); err == nil || !strings.Contains(err.Error(), "shellEnv") {
			t.Fatalf("shellEnv %v accepted: %v", bad, err)
		}
		d.Close()
		owner.Close()
	}
	home, c := daemonHome(t, false)
	c.ShellEnv = map[string]string{"npm_config_offline": "true", "PIP_NO_INDEX": "1"}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	d := &daemonRuntime{command: "chat", home: home, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.engine.Config.ShellEnv["npm_config_offline"] != "true" || d.engine.Config.ShellEnv["PIP_NO_INDEX"] != "1" {
		t.Fatalf("ShellEnv=%v", d.engine.Config.ShellEnv)
	}
}
