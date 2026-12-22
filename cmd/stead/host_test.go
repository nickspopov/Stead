package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

// hostRoot is an isolated root with host.json and one home per profile config.
func hostRoot(t *testing.T, profiles map[string]config) string {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	node, err := exec.LookPath("node")
	if python == "" || err != nil {
		t.Skip("host tests need STEAD_TEST_PYTHON and node")
	}
	repo, _ := filepath.Abs("../..")
	bridge, _ := filepath.Abs("testdata/fake-bridge.mjs")
	root, err := os.MkdirTemp("", "stead-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	root, _ = filepath.EvalSymlinks(root)
	writeJSON := func(path string, v any) {
		data, _ := json.Marshal(v)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(filepath.Join(root, "host.json"), hostConfig{Python: python, Node: node, Repository: repo, BridgeScript: bridge})
	for id, c := range profiles {
		home := filepath.Join(root, "agents", id)
		writeJSON(filepath.Join(home, "config.json"), c)
		mem, err := memory.Open(filepath.Join(home, "memory"))
		if err != nil {
			t.Fatal(err)
		}
		if err = mem.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeSkill(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: Fixture skill " + name + ".\n---\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// fakeSlack answers invalid_auth to the default profile's env app token (its
// transport fails and is re-run by the host) and a retryable error to every
// other app token (its transport keeps running, not connected).
type fakeSlack struct {
	mu     sync.Mutex
	tokens map[string]int
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.tokens[token]++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/apps.connections.open") && token == "xapp-env":
		fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`)
	case strings.HasSuffix(r.URL.Path, "/apps.connections.open"):
		fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`)
	default:
		fmt.Fprint(w, `{"ok":true,"user_id":"UBOT"}`)
	}
}

func (f *fakeSlack) count(token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[token]
}

func (f *fakeSlack) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for token := range f.tokens {
		out = append(out, token)
	}
	return out
}

// rawGet does not follow redirects.
func rawGet(t *testing.T, api *apiClient, path string) (int, string) {
	t.Helper()
	client := *api.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Get("http://localhost" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

func listProfiles(t *testing.T, api *apiClient) map[string]localapi.Profile {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "http://localhost/v1/profiles", nil)
	res, err := api.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var list localapi.ProfileList
	if err = json.NewDecoder(res.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	out := map[string]localapi.Profile{}
	for _, p := range list.Profiles {
		out[p.ID] = p
	}
	return out
}

func waitProfiles(t *testing.T, api *apiClient, errc chan error, done func(map[string]localapi.Profile) bool) map[string]localapi.Profile {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var last map[string]localapi.Profile
	for time.Now().Before(deadline) {
		select {
		case err := <-errc:
			t.Fatalf("host exited early: %v", err)
		default:
		}
		if _, err := os.Stat(api.socket); err == nil {
			if last = listProfiles(t, api); done(last) {
				return last
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("profiles never reached the expected state: %+v", last)
	return nil
}

// ask creates a conversation in a profile and waits for its answer.
func ask(t *testing.T, api *apiClient, profile, request, text string) string {
	t.Helper()
	ctx := context.Background()
	base := "/v1/profiles/" + profile
	code, created, err := api.do(ctx, http.MethodPost, base+"/commands", map[string]any{"request_id": request + "-create", "type": "conversation.create", "payload": map[string]any{"name": request}})
	if err != nil || code != http.StatusOK {
		t.Fatalf("%s create %d %v %v", profile, code, created, err)
	}
	conversation, _ := created["conversation_id"].(string)
	code, receipt, err := api.do(ctx, http.MethodPost, base+"/commands", map[string]any{"request_id": request, "type": "input.submit", "conversation_id": conversation, "payload": map[string]any{"text": text, "mode": "follow_up"}})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("%s input %d %v %v", profile, code, receipt, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		code, receipt, err = api.do(ctx, http.MethodGet, base+"/commands/"+request, nil)
		if err == nil && code == http.StatusOK && receipt["work_status"] == "completed" {
			return conversation
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s work %s never completed: %v", profile, request, receipt)
	return ""
}

func history(t *testing.T, home, conversation string) string {
	t.Helper()
	db, err := store.OpenReadOnly(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	messages, err := db.Messages(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range messages {
		texts = append(texts, m.Role+":"+m.Text)
	}
	return strings.Join(texts, "\n")
}

func TestHostServesProfilesWithIsolatedFailures(t *testing.T) {
	slackIDs := config{Provider: "fake", Model: "echo", OwnerUserID: "U1", WorkspaceID: "T1"}
	withRefs := func(c config, bot, app string) config {
		c.Slack = &profileSlackConfig{BotTokenRef: bot, AppTokenRef: app}
		return c
	}
	kira := withRefs(slackIDs, "keychain:test-kira-bot", "keychain:test-kira-app")
	kira.Name = "Kira"
	plain := config{Provider: "fake", Model: "echo"}
	bad := plain
	bad.Mode = "stream"
	// A reference field holding a pasted token must never reach any diagnostic.
	const marker = "LEAKMARKER"
	leak := withRefs(slackIDs, "xoxb-"+marker+"-bot", "xapp-"+marker+"-app")
	root := hostRoot(t, map[string]config{"default": slackIDs, "kira": kira, "solo": slackIDs, "boom": withRefs(slackIDs, "keychain:test-boom", "keychain:test-boom"), "bad": bad, "paused": plain, "leak": leak})
	writeSkill(t, filepath.Join(root, "skills"), "shared-skill")
	writeSkill(t, filepath.Join(root, "agents", "kira", "skills"), "kira-skill")
	if err := os.MkdirAll(filepath.Join(root, "agents", "paused", "service"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents", "paused", "service", "status.json"), []byte(`{"state":"stopped","intent":"stopped"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Process env carries the default profile's tokens; no other profile may use them.
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-env")
	t.Setenv("SLACK_APP_TOKEN", "xapp-env")
	slackAPI := &fakeSlack{tokens: map[string]int{}}
	server := httptest.NewServer(slackAPI)
	defer server.Close()

	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	h.slackAPIURL, h.slackRetry = server.URL+"/api/", 50*time.Millisecond
	h.slackTokens = func(ctx context.Context, id string, c config) (string, string, error) {
		switch id {
		case "kira":
			return "xoxb-kira", "xapp-kira", nil
		case "boom":
			panic("synthetic profile panic")
		}
		return resolveSlackTokens(ctx, id, c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)

	profiles := waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool {
		return p["default"].State == profileRunning && p["kira"].State == profileRunning && p["solo"].State == profileRunning &&
			p["default"].Slack != nil && strings.Contains(p["default"].Slack.Error, "invalid_auth") && p["boom"].State == profileFailed &&
			p["leak"].Slack != nil && p["leak"].Slack.Error != ""
	})
	if got := profiles["boom"]; got.State != profileFailed || !strings.Contains(got.Error, "synthetic profile panic") {
		t.Fatalf("panicking profile: %+v", got)
	}
	if got := profiles["bad"]; got.State != profileFailed || !strings.Contains(got.Error, `mode "stream"`) {
		t.Fatalf("unsupported mode: %+v", got)
	}
	if got := profiles["paused"]; got.State != profileStopped {
		t.Fatalf("stopped intent: %+v", got)
	}
	if got := profiles["kira"]; got.Name != "Kira" || got.Mode != localapi.ModeHarness || got.Model != "fake/echo" || got.Slack == nil || !got.Slack.Configured || got.Slack.Error != "" {
		t.Fatalf("kira: %+v", got)
	}
	if got := profiles["solo"]; got.Slack != nil || got.Name != "Solo" {
		t.Fatalf("a non-default profile must not get Slack from process env: %+v", got)
	}
	if profiles["default"].Name != "Stead" {
		t.Fatalf("default name: %+v", profiles["default"])
	}
	if got := profiles["leak"]; got.State != profileRunning || got.Slack.Error != errSecretRefMalformed.Error() {
		t.Fatalf("malformed reference: %+v", got)
	}
	_, listed := rawGet(t, api, "/v1/profiles")
	status, err := service.Request(ctx, root, "status")
	statusJSON, _ := json.Marshal(status)
	diagnostics := listed + string(statusJSON)
	for _, id := range []string{"default", "kira", "leak"} {
		data, _ := os.ReadFile(filepath.Join(root, "agents", id, "service", "status.json"))
		diagnostics += string(data)
	}
	if err != nil || strings.Contains(diagnostics, marker) || strings.Contains(diagnostics, "xoxb-") || strings.Contains(diagnostics, "xapp-") {
		t.Fatalf("token or reference value in diagnostics (%v): %s", err, diagnostics)
	}

	// The default profile's Slack keeps failing and being re-run; both profiles still answer.
	deadline := time.Now().Add(10 * time.Second)
	for slackAPI.count("xapp-env") < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if slackAPI.count("xapp-env") < 3 || slackAPI.count("xapp-kira") == 0 {
		t.Fatalf("Slack transports: env %d, kira %d", slackAPI.count("xapp-env"), slackAPI.count("xapp-kira"))
	}
	for _, token := range slackAPI.seen() {
		if token != "xoxb-env" && token != "xapp-env" && token != "xoxb-kira" && token != "xapp-kira" {
			t.Fatalf("unexpected Slack token %q", token)
		}
	}
	a := ask(t, api, "default", "a-1", "hello from A")
	b := ask(t, api, "kira", "b-1", "hello from B")
	if got := history(t, filepath.Join(root, "agents", "default"), a); !strings.Contains(got, "assistant:echo hello from A") {
		t.Fatalf("default history: %s", got)
	}
	if got := history(t, filepath.Join(root, "agents", "kira"), b); !strings.Contains(got, "assistant:echo hello from B") {
		t.Fatalf("kira history: %s", got)
	}
	kiraDB, err := store.OpenReadOnly(filepath.Join(root, "agents", "kira", "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = kiraDB.Messages(ctx, a); err == nil {
		t.Fatal("default conversation visible in kira")
	}
	kiraDB.Close()
	for profile, want := range map[string][]string{"default": {"shared-skill"}, "kira": {"shared-skill", "kira-skill"}} {
		code, body, err := api.do(ctx, http.MethodGet, "/v1/profiles/"+profile+"/skills", nil)
		raw, _ := json.Marshal(body)
		if err != nil || code != http.StatusOK {
			t.Fatalf("%s skills %d %v", profile, code, err)
		}
		for _, name := range want {
			if !strings.Contains(string(raw), `"`+name+`"`) {
				t.Fatalf("%s skills miss %s: %s", profile, name, raw)
			}
		}
		if profile == "default" && strings.Contains(string(raw), "kira-skill") {
			t.Fatalf("kira's skill visible in default: %s", raw)
		}
	}
	for path, want := range map[string]string{"/v1/profiles/boom/conversations": "409 profile_unavailable", "/v1/profiles/paused/conversations": "409 profile_unavailable",
		"/v1/profiles/nobody/conversations": "404 not_found", "/v1/profiles/kira": "200 ", "/v1/info": "200 "} {
		code, body := rawGet(t, api, path)
		var apiErr localapi.Error
		json.Unmarshal([]byte(body), &apiErr)
		if got := fmt.Sprintf("%d %s", code, apiErr.Code); got != want {
			t.Fatalf("%s: %s %s", path, got, body)
		}
	}
	// stead CLI started from kira's kernel or shells targets kira's home.
	kernelEnv := ask(t, api, "kira", "b-env", `py:import os; print(os.environ["STEAD_HOME"])`)
	if got := history(t, filepath.Join(root, "agents", "kira"), kernelEnv); !strings.Contains(got, filepath.Join(root, "agents", "kira")+`\n`) {
		t.Fatalf("kira kernel STEAD_HOME: %s", got)
	}
	if _, err := service.Acquire(filepath.Join(root, "agents", "kira")); !errors.Is(err, service.ErrOwned) {
		t.Fatalf("profile lock: %v", err)
	}
	// The host cancels its own ctx while stopping, so the request needs its own.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopCancel()
	if _, err := service.Request(stopCtx, root, "stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-errc:
		if err != nil {
			t.Fatalf("intentional stop: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("host did not stop")
	}
	status, err = service.ReadStatus(filepath.Join(root, "agents", "kira"))
	if err != nil || status.Running || status.Intent != "running" {
		t.Fatalf("kira after host stop: %+v %v", status, err)
	}
}

func TestResolveSlackTokensNeverBorrowsEnvForOtherProfiles(t *testing.T) {
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-env")
	t.Setenv("SLACK_APP_TOKEN", "xapp-env")
	c := config{OwnerUserID: "U1", WorkspaceID: "T1"}
	if bot, app, err := resolveSlackTokens(context.Background(), "default", c); err != nil || bot != "xoxb-env" || app != "xapp-env" {
		t.Fatalf("default: %q %q %v", bot, app, err)
	}
	if bot, app, err := resolveSlackTokens(context.Background(), "kira", c); err != nil || bot != "" || app != "" {
		t.Fatalf("kira borrowed env tokens: %q %q %v", bot, app, err)
	}
	c.Slack = &profileSlackConfig{BotTokenRef: "env:SLACK_BOT_TOKEN", AppTokenRef: "env:SLACK_APP_TOKEN"}
	if bot, app, err := resolveSlackTokens(context.Background(), "kira", c); err != errSecretRefMalformed || bot != "" || app != "" {
		t.Fatalf("env reference accepted: %q %q %v", bot, app, err)
	}
	if slackConfigured("kira", config{OwnerUserID: "U1", WorkspaceID: "T1"}) || !slackConfigured("default", config{OwnerUserID: "U1", WorkspaceID: "T1"}) || !slackConfigured("kira", c) {
		t.Fatal("slackConfigured must use process env only for the default profile")
	}
}

func TestNewHostRequiresInstallationFields(t *testing.T) {
	root := t.TempDir()
	if _, err := newHost(root); err == nil || !strings.Contains(err.Error(), "host configuration") {
		t.Fatalf("missing host.json: %v", err)
	}
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{"python":"python3"}`), 0600)
	if _, err := newHost(root); err == nil || !strings.Contains(err.Error(), "repository is required") {
		t.Fatalf("incomplete host.json: %v", err)
	}
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{"repository":"/missing"}`), 0600)
	if _, err := newHost(root); err == nil || !strings.Contains(err.Error(), "/missing/"+bundledPython) {
		t.Fatalf("release without a runtime: %v", err)
	}
}

func TestNewHostEnvironmentOverrides(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{"python":"python3","node":"node","repository":"/repo"}`), 0600)
	h, err := newHost(root)
	if err != nil || h.authFile != filepath.Join(root, "auth", "providers.json") || h.slackAPIURL != "" {
		t.Fatalf("defaults: %v %+v", err, h)
	}
	shared := filepath.Join(t.TempDir(), "shared", "providers.json")
	t.Setenv("STEAD_AUTH_FILE", shared)
	t.Setenv("STEAD_SLACK_API_URL", "http://127.0.0.1:9/api/")
	if h, err = newHost(root); err != nil || h.authFile != shared || h.slackAPIURL != "http://127.0.0.1:9/api/" {
		t.Fatalf("overrides: %v %+v", err, h)
	}
	t.Setenv("STEAD_SLACK_API_URL", "127.0.0.1:9")
	if _, err = newHost(root); err == nil || !strings.Contains(err.Error(), "STEAD_SLACK_API_URL") {
		t.Fatalf("invalid Slack URL accepted: %v", err)
	}
	t.Setenv("STEAD_SLACK_API_URL", "")
	t.Setenv("STEAD_AUTH_FILE", "auth/providers.json")
	if _, err = newHost(root); err == nil || !strings.Contains(err.Error(), "STEAD_AUTH_FILE must be an absolute path") {
		t.Fatalf("relative auth file accepted: %v", err)
	}
}

func TestHostDaemonRoutesSurviveDefaultFailure(t *testing.T) {
	bad := config{Provider: "fake", Model: "echo", Mode: "stream"}
	root := hostRoot(t, map[string]config{"default": bad, "kira": {Provider: "fake", Model: "echo"}, "broken": {}})
	os.WriteFile(filepath.Join(root, "agents", "broken", "config.json"), []byte("{"), 0600)
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	h.config.DefaultAgent = "ghost"
	if err = h.run(context.Background(), func() {}); err == nil || !strings.Contains(err.Error(), `defaultAgent "ghost"`) {
		t.Fatalf("unknown defaultAgent: %v", err)
	}
	if h, err = newHost(root); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)
	profiles := waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool { return p["kira"].State == profileRunning })
	if got := profiles["broken"]; got.State != profileFailed || got.Model != "" {
		t.Fatalf("unparsable profile: %+v", got)
	}
	status, err := service.Request(ctx, root, "status")
	if err != nil || status.State != "running" {
		t.Fatalf("root status after composition: %+v %v", status, err)
	}
	for _, path := range []string{"/v1/info", "/v1/models"} {
		if code, body := rawGet(t, api, path); code != http.StatusOK {
			t.Fatalf("%s with default failed: %d %s", path, code, body)
		}
	}
	cancel()
	if err = <-errc; err == nil || !strings.Contains(err.Error(), "restart requested") {
		t.Fatalf("host exit: %v", err)
	}
}
