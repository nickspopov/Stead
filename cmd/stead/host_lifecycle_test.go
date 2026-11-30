package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/webgateway"
)

// TestHostLifecycleEventsAndWeb: create/rename/stop/start/restart/archive
// through the root API, the merged event stream and the root web gateway.
func TestHostLifecycleEventsAndWeb(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Provider: "fake", Model: "echo", OwnerUserID: "U1", WorkspaceID: "T1"}, "kira": {Provider: "fake", Model: "echo", Name: "Kira"}})
	mem, _ := memory.Open(filepath.Join(root, "agents", "default", "memory"))
	if err := mem.Write(context.Background(), "human.md", "# Human\n\nLikes tea.\n", "facts"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	// kira is the configured primary: archiving it must be refused.
	hostJSON, _ := os.ReadFile(filepath.Join(root, "host.json"))
	hostJSON = []byte(strings.Replace(string(hostJSON), "{", `{"defaultAgent":"kira",`, 1))
	if err := os.WriteFile(filepath.Join(root, "host.json"), hostJSON, 0600); err != nil {
		t.Fatal(err)
	}
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	h.config.Web = &webConfig{Listen: addr}
	token, err := webgateway.CreateToken(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool {
		return p["default"].State == profileRunning && p["kira"].State == profileRunning
	})

	// Merged stream on the root socket.
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, "http://localhost/v1/events", nil)
	res, err := api.client.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("events: %v %v", res, err)
	}
	events := make(chan localapi.Event, 1024)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(res.Body)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				var e localapi.Event
				json.Unmarshal([]byte(data), &e)
				events <- e
			}
		}
	}()
	seen := map[string]bool{}
	expect := func(want ...string) {
		t.Helper()
		deadline := time.After(30 * time.Second)
		for _, w := range want {
			for !seen[w] {
				select {
				case e := <-events:
					key := e.ProfileID + " " + e.Kind
					if e.Kind == localapi.EventProfileChanged {
						var p localapi.Profile
						json.Unmarshal(e.Payload, &p)
						key += " " + p.State + " " + p.Name
					}
					seen[key] = true
				case <-deadline:
					t.Fatalf("event %q not seen; seen %v", w, seen)
				}
			}
		}
	}
	ask(t, api, "default", "l-default", "hello default")
	ask(t, api, "kira", "l-kira", "hello kira")
	expect("default run.finished", "kira run.finished")

	code, created, err := api.do(ctx, http.MethodPost, "/v1/profiles", map[string]any{"name": "Nova", "role": "tester"})
	if err != nil || code != http.StatusCreated || created["id"] != "nova" || created["state"] != profileStarting {
		t.Fatalf("create: %d %v %v", code, created, err)
	}
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool { return p["nova"].State == profileRunning })
	expect("nova profile.changed starting Nova", "nova profile.changed running Nova")
	ask(t, api, "nova", "l-nova", "hello nova")
	novaMemory, _ := memory.Open(filepath.Join(root, "agents", "nova", "memory"))
	persona, _ := novaMemory.Read(ctx, "persona.md")
	human, _ := novaMemory.Read(ctx, "human.md")
	if !strings.Contains(persona, "I am Nova, the owner's agent. Role: tester.") || !strings.Contains(human, "Likes tea.") {
		t.Fatalf("nova seed: %q %q", persona, human)
	}
	if code, renamed, _ := api.do(ctx, http.MethodPatch, "/v1/profiles/nova", map[string]any{"name": "Nova Prime"}); code != http.StatusOK || renamed["name"] != "Nova Prime" {
		t.Fatalf("rename: %d %v", code, renamed)
	}
	expect("nova profile.changed running Nova Prime")
	for path, want := range map[string]int{"/v1/profiles/nova": http.StatusConflict, "/v1/profiles/default": http.StatusConflict} {
		if code, body, _ := api.do(ctx, http.MethodDelete, path, nil); code != want || body["code"] != localapi.CodeConflict {
			t.Fatalf("DELETE %s: %d %v", path, code, body)
		}
	}

	if code, stopped, _ := api.do(ctx, http.MethodPost, "/v1/profiles/kira/stop", nil); code != http.StatusOK || stopped["state"] != profileStopped {
		t.Fatalf("stop: %d %v", code, stopped)
	}
	expect("kira profile.changed stopped Kira")
	if code, body, _ := api.do(ctx, http.MethodDelete, "/v1/profiles/kira", nil); code != http.StatusConflict || !strings.Contains(body["message"].(string), "defaultAgent") {
		t.Fatalf("DELETE primary kira: %d %v", code, body)
	}
	// from names a profile id, never a path outside the registry.
	if code, body, _ := api.do(ctx, http.MethodPost, "/v1/profiles", map[string]any{"name": "Evil", "from": "../agents/default"}); code != http.StatusBadRequest {
		t.Fatalf("create from outside: %d %v", code, body)
	}
	if code, body := rawGet(t, api, "/v1/profiles/kira/conversations"); code != http.StatusConflict {
		t.Fatalf("stopped kira: %d %s", code, body)
	}
	if status, err := service.ReadStatus(filepath.Join(root, "agents", "kira")); err != nil || status.Intent != "stopped" || status.Running {
		t.Fatalf("kira intent: %+v %v", status, err)
	}
	if code, started, _ := api.do(ctx, http.MethodPost, "/v1/profiles/kira/start", nil); code != http.StatusAccepted || started["state"] != profileStarting {
		t.Fatalf("start: %d %v", code, started)
	}
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool { return p["kira"].State == profileRunning })
	ask(t, api, "kira", "l-kira-2", "after start")
	if code, _, _ := api.do(ctx, http.MethodPost, "/v1/profiles/kira/start", nil); code != http.StatusOK {
		t.Fatalf("start running: %d", code)
	}
	if code, _, _ := api.do(ctx, http.MethodPost, "/v1/profiles/nova/restart", nil); code != http.StatusAccepted {
		t.Fatalf("restart: %d", code)
	}
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool { return p["nova"].State == profileRunning })
	expect("nova resync")
	ask(t, api, "nova", "l-nova-2", "after restart")
	expect("nova run.finished")

	// The root web gateway reaches every profile with one device token.
	web := func(method, path string, body ...string) (int, string) {
		req, _ := http.NewRequest(method, "http://"+addr+path, strings.NewReader(strings.Join(body, "")))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b strings.Builder
		bufio.NewReader(res.Body).WriteTo(&b)
		return res.StatusCode, b.String()
	}
	if code, body := web("GET", "/v1/profiles"); code != 200 || !strings.Contains(body, `"id":"nova"`) || !strings.Contains(body, `"id":"kira"`) {
		t.Fatalf("web profiles: %d %s", code, body)
	}
	for _, p := range []string{"default", "kira", "nova"} {
		if code, body := web("GET", "/v1/profiles/"+p+"/conversations"); code != 200 {
			t.Fatalf("web %s: %d %s", p, code, body)
		}
	}
	if code, body := web("POST", "/v1/profiles/nova/conversations/x/attachments/path"); code != http.StatusForbidden {
		t.Fatalf("web host-path route: %d %s", code, body)
	}
	if code, body := web("POST", "/v1/profiles", `{"name":"Evil","from":"./default"}`); code != http.StatusBadRequest {
		t.Fatalf("web create from outside: %d %s", code, body)
	}

	if code, _, _ := api.do(ctx, http.MethodPost, "/v1/profiles/nova/stop", nil); code != http.StatusOK {
		t.Fatalf("stop nova: %d", code)
	}
	code, archived, _ := api.do(ctx, http.MethodDelete, "/v1/profiles/nova", nil)
	if code != http.StatusOK || !strings.HasPrefix(archived["archive"].(string), "nova-") {
		t.Fatalf("archive: %d %v", code, archived)
	}
	expect("nova profile.changed archived Nova Prime")
	if _, err := os.Stat(filepath.Join(root, "archive", archived["archive"].(string), "config.json")); err != nil {
		t.Fatal(err)
	}
	if code, _ := rawGet(t, api, "/v1/profiles/nova"); code != http.StatusNotFound {
		t.Fatalf("archived nova: %d", code)
	}

	// Every profile stopped: the list and lifecycle still answer, so a client can recover.
	for _, id := range []string{"default", "kira"} {
		if code, _, _ := api.do(ctx, http.MethodPost, "/v1/profiles/"+id+"/stop", nil); code != http.StatusOK {
			t.Fatalf("stop %s: %d", id, code)
		}
	}
	if code, _ := rawGet(t, api, "/v1/info"); code != http.StatusServiceUnavailable {
		t.Fatalf("info with nothing running: %d", code)
	}
	if listed := listProfiles(t, api); listed["default"].State != profileStopped || listed["kira"].State != profileStopped {
		t.Fatalf("all stopped list: %v", listed)
	}
	if code, _, _ := api.do(ctx, http.MethodPost, "/v1/profiles/default/start", nil); code != http.StatusAccepted {
		t.Fatalf("start default from all stopped: %d", code)
	}
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool { return p["default"].State == profileRunning })
	if code, _ := rawGet(t, api, "/v1/info"); code != http.StatusOK {
		t.Fatalf("info after start: %d", code)
	}
	stopStream()
	// ctx is the host's own context, which the stop handler cancels.
	stopCtx, stopDone := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopDone()
	if _, err := service.Request(stopCtx, root, "stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-errc:
		if err != nil {
			t.Fatalf("host stop: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("host did not stop")
	}
}

// A stop that arrives once the control socket answers but before the initial
// launches are registered must wait for them and stop the profile. The host's
// stderr is a full pipe, so the web gateway's startup line blocks run() between
// publishing the socket and launching until the test drains it.
func TestHostEarlyStopWaitsForInitialLaunches(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Provider: "fake", Model: "echo"}, "kira": {Provider: "fake", Model: "echo"}})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	h.config.Web = &webConfig{Listen: "127.0.0.1:0"}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	chunk := make([]byte, 4096)
	writer.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	for {
		if _, err := writer.Write(chunk); err != nil {
			break
		}
	}
	writer.SetWriteDeadline(time.Time{})
	saved := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = saved }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)
	type answer struct {
		code  int
		state any
	}
	stopped := make(chan answer, 1)
	go func() {
		for {
			code, body, err := api.do(ctx, http.MethodPost, "/v1/profiles/kira/stop", nil)
			if err == nil {
				stopped <- answer{code, body["state"]}
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(500 * time.Millisecond) // the stop reaches the socket while run() is blocked
	go io.Copy(io.Discard, reader)
	got := <-stopped
	if got.code != http.StatusOK || got.state != profileStopped {
		t.Fatalf("early stop answered %d state %v; want 200 stopped", got.code, got.state)
	}
	api2 := newAPIClient(t, root)
	waitProfiles(t, api2, errc, func(p map[string]localapi.Profile) bool {
		return p["kira"].State == profileStopped && p["default"].State == profileRunning
	})
	cancel()
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "restart requested") {
		t.Fatalf("host run: %v", err)
	}
}

func TestSlackFailureNotifiesProfileChange(t *testing.T) {
	h := &steadHost{changed: make(chan struct{}), slackRetry: time.Hour,
		slackTokens: func(context.Context, string, config) (string, string, error) { return "", "", errors.New("no tokens") }}
	changed := h.changes()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.runSlack(ctx, "kira", &slackSlot{}, &daemonRuntime{}); close(done) }()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("Slack failure did not notify")
	}
	cancel()
	<-done
}
