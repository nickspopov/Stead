package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/service"
)

// fakeKeychain replaces /usr/bin/security with a script that keeps items as
// files in dir: `-i` reads one add-generic-password line, find-generic-password -s S -w prints S.
func fakeKeychain(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "security")
	body := "#!/bin/sh\nset -e\nif [ \"$1\" = -i ]; then\n  read -r cmd u a account s service w token\n  printf %s \"$token\" > \"" + dir + "/item-$service\"\n  exit 0\nfi\n[ \"$1\" = find-generic-password ] && [ -f \"" + dir + "/item-$3\" ] || exit 44\ncat \"" + dir + "/item-$3\"\necho\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	previous := securityTool
	securityTool = script
	t.Cleanup(func() { securityTool = previous })
	return dir
}

// fakeSocket is one Slack app's Socket Mode endpoint: it pushes frames to the
// connected agent and counts acknowledgements.
type fakeSocket struct {
	server    *httptest.Server
	frames    chan string
	mu        sync.Mutex
	acked     int
	connected chan struct{}
	once      sync.Once
}

func newFakeSocket(t *testing.T) *fakeSocket {
	f := &fakeSocket{frames: make(chan string, 16), connected: make(chan struct{})}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		f.once.Do(func() { close(f.connected) })
		ctx := r.Context()
		go func() {
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
				f.mu.Lock()
				f.acked++
				f.mu.Unlock()
			}
		}()
		for {
			select {
			case frame := <-f.frames:
				if conn.Write(ctx, websocket.MessageText, []byte(frame)) != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeSocket) send(envelope, kind string, payload map[string]any) {
	raw, _ := json.Marshal(map[string]any{"envelope_id": envelope, "type": kind, "payload": payload})
	f.frames <- string(raw)
}

// slackApps is the Web API of several fake Slack apps, routed by token.
type slackApps struct {
	sockets map[string]*fakeSocket // app token -> its socket
	bots    map[string]string      // bot token -> bot user ID
	mu      sync.Mutex
	posts   map[string][]string // bot token -> request bodies of chat.* calls
	tokens  map[string]bool
}

func (s *slackApps) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	body, _ := io.ReadAll(r.Body)
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	s.mu.Lock()
	s.tokens[token] = true
	if strings.HasPrefix(method, "chat.") {
		s.posts[token] = append(s.posts[token], string(body))
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case method == "apps.connections.open" && s.sockets[token] != nil:
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(s.sockets[token].server.URL, "http")})
	case method == "apps.connections.open":
		fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`)
	case method == "auth.test":
		fmt.Fprintf(w, `{"ok":true,"user_id":%q,"bot_id":"B-%s"}`, s.bots[token], s.bots[token])
	default:
		fmt.Fprint(w, `{"ok":true,"ts":"900.1","message_ts":"900.1","messages":[]}`)
	}
}

func (s *slackApps) posted(bot, text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, body := range s.posts[bot] {
		if strings.Contains(body, text) {
			n++
		}
	}
	return n
}

// Two agents in one host, each with its own Slack app and Socket Mode
// connection: slash command names and channelMentionOnly per profile, tokens
// from set-tokens (Keychain refs), and no token text in any diagnostic.
func TestHostRunsOneSlackAppPerProfile(t *testing.T) {
	ids := config{Provider: "fake", Model: "echo", OwnerUserID: "U1", WorkspaceID: "T1"}
	kira := ids
	kira.Name = "Kira"
	root := hostRoot(t, map[string]config{"default": ids, "kira": kira})
	keychain := fakeKeychain(t)
	t.Setenv("SLACK_BOT_TOKEN", "")
	t.Setenv("SLACK_APP_TOKEN", "")
	tokens := map[string][2]string{"default": {"xoxb-stead-SECRET1", "xapp-stead-SECRET2"}, "kira": {"xoxb-kira-SECRET3", "xapp-kira-SECRET4"}}
	var cliOutput bytes.Buffer
	for id, pair := range tokens {
		if err := agentSlackCommand([]string{id, "set-tokens", "--root", root}, strings.NewReader(pair[0]+"\n"+pair[1]+"\n"), &cliOutput, &cliOutput); err != nil {
			t.Fatalf("set-tokens %s: %v", id, err)
		}
	}
	if items, _ := os.ReadDir(keychain); len(items) != 5 { // script + 4 items
		t.Fatalf("keychain items: %d", len(items))
	}

	sockets := map[string]*fakeSocket{"default": newFakeSocket(t), "kira": newFakeSocket(t)}
	apps := &slackApps{sockets: map[string]*fakeSocket{tokens["default"][1]: sockets["default"], tokens["kira"][1]: sockets["kira"]},
		bots: map[string]string{tokens["default"][0]: "USTEAD", tokens["kira"][0]: "UKIRA"}, posts: map[string][]string{}, tokens: map[string]bool{}}
	server := httptest.NewServer(apps)
	defer server.Close()

	logs, err := os.Create(filepath.Join(t.TempDir(), "host.log"))
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = logs
	defer func() { os.Stderr = stderr }()
	t.Setenv("STEAD_SLACK_API_URL", server.URL+"/api/") // the fake also hands out the Socket Mode URLs
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	api := newAPIClient(t, root)
	waitProfiles(t, api, errc, func(p map[string]localapi.Profile) bool {
		return p["default"].Slack != nil && p["default"].Slack.Connected && p["kira"].Slack != nil && p["kira"].Slack.Connected
	})

	slash := func(command string) map[string]any {
		return map[string]any{"team_id": "T1", "user_id": "U1", "channel_id": "D9", "trigger_id": "trigger" + command, "command": command, "text": "help"}
	}
	event := func(id string, e map[string]any) map[string]any {
		return map[string]any{"team_id": "T1", "event_id": id, "event": e}
	}
	for id, bot := range map[string]string{"default": "USTEAD", "kira": "UKIRA"} {
		s := sockets[id]
		s.send(id+"-stead", "slash_commands", slash("/stead"))
		s.send(id+"-kira", "slash_commands", slash("/kira"))
		s.send(id+"-mention", "events_api", event("mention", map[string]any{"type": "app_mention", "user": "U1", "channel": "C1", "ts": "10.0", "text": "<@" + bot + "> start " + id}))
		s.send(id+"-dm", "events_api", event("dm", map[string]any{"type": "message", "user": "U1", "channel": "D1", "channel_type": "im", "ts": "20.0", "text": "dm for " + id}))
	}
	steadBot, kiraBot := tokens["default"][0], tokens["kira"][0]
	waitFor := func(what string, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !done() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: stead %v kira %v", what, apps.posts[steadBot], apps.posts[kiraBot])
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("mentions and DMs answered", func() bool {
		return apps.posted(steadBot, "start default") > 0 && apps.posted(kiraBot, "start kira") > 0 &&
			apps.posted(steadBot, "dm for default") > 0 && apps.posted(kiraBot, "dm for kira") > 0
	})
	// Plain owner replies in the bound channel threads: only the default agent wakes.
	for id := range sockets {
		sockets[id].send(id+"-follow", "events_api", event("follow", map[string]any{"type": "message", "user": "U1", "channel": "C1", "channel_type": "channel", "thread_ts": "10.0", "ts": "11.0", "text": "follow up " + id}))
	}
	waitFor("default answers the plain thread reply", func() bool { return apps.posted(steadBot, "follow up default") > 0 })
	waitFor("help replies", func() bool {
		return apps.posted(steadBot, "owner controls") == 1 && apps.posted(kiraBot, "owner controls") == 1
	})
	waitFor("all frames acknowledged", func() bool {
		for _, s := range sockets {
			s.mu.Lock()
			acked := s.acked
			s.mu.Unlock()
			if acked != 5 {
				return false
			}
		}
		return true
	})
	if apps.posted(steadBot, "/stead model") != 1 || apps.posted(steadBot, "/kira") != 0 || apps.posted(kiraBot, "/kira model") != 1 || apps.posted(kiraBot, "/stead") != 0 {
		t.Fatalf("slash command replies: stead %v kira %v", apps.posts[steadBot], apps.posts[kiraBot])
	}
	for token := range apps.tokens {
		if token != steadBot && token != kiraBot && token != tokens["default"][1] && token != tokens["kira"][1] {
			t.Fatalf("unexpected Slack token %q", token)
		}
	}

	_, listed := rawGet(t, api, "/v1/profiles")
	status, err := service.Request(ctx, root, "status")
	if err != nil {
		t.Fatal(err)
	}
	statusJSON, _ := json.Marshal(status)
	if _, err := service.Request(context.Background(), root, "stop"); err != nil {
		t.Fatal(err)
	}
	if err = <-errc; err != nil {
		t.Fatalf("host stop: %v", err)
	}
	os.Stderr = stderr
	logged, _ := os.ReadFile(logs.Name())
	diagnostics := map[string]string{"set-tokens output": cliOutput.String(), "host log": string(logged), "/v1/profiles": listed, "status": string(statusJSON)}
	filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			data, _ := os.ReadFile(path)
			diagnostics[path] = string(data)
		}
		return nil
	})
	for where, text := range diagnostics {
		for _, pair := range tokens {
			if strings.Contains(text, pair[0]) || strings.Contains(text, pair[1]) || strings.Contains(text, "SECRET") {
				t.Fatalf("token text in %s", where)
			}
		}
	}
	// Kira acknowledged the plain thread reply without recording it (accepted inputs are recorded before the ack).
	ledger, err := sql.Open("sqlite", filepath.Join(root, "agents", "kira", "slack.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	var recorded, follow int
	if err = ledger.QueryRow(`SELECT count(*), count(CASE WHEN body LIKE '%follow up%' THEN 1 END) FROM inbox`).Scan(&recorded, &follow); err != nil || recorded != 3 || follow != 0 || apps.posted(kiraBot, "follow up") != 0 {
		t.Fatalf("mention-only kira recorded %d inputs, %d plain thread replies (%v)", recorded, follow, err)
	}
	var c config
	data, _ := os.ReadFile(filepath.Join(root, "agents", "kira", "config.json"))
	if err = json.Unmarshal(data, &c); err != nil || c.Name != "Kira" || c.Slack == nil || c.Slack.BotTokenRef != "keychain:stead-slack-bot:kira" || c.Slack.AppTokenRef != "keychain:stead-slack-app:kira" {
		t.Fatalf("kira config after set-tokens: %s", data)
	}
}
