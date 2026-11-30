package acceptance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("acceptance state did not settle")
}

func TestSlackTransportDurableDedupContinuityAndUnknownRestart(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		python, _ = exec.LookPath("python3.13")
	}
	if _, err := os.Stat(python); err != nil {
		t.Fatal("set STEAD_TEST_PYTHON to installed interpreter: ", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(root, "history.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	runtime := &engine.Engine{Store: db, Provider: &provider.Bridge{Node: python, Script: filepath.Join(repo, "tests/acceptance/fake_provider.py"), Env: []string{"PATH=/usr/bin:/bin", "HOME=" + root}}, Config: engine.Config{Python: python, KernelScript: filepath.Join(repo, "python/stead_repl.py"), Provider: "kimi-coding", Model: "fixture", System: "Synthetic Slack acceptance"}}
	defer runtime.Close()
	sockets := make(chan *websocket.Conn, 4)
	var mu sync.Mutex
	posts := []map[string]any{}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/apps.connections.open", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(server.URL, "http") + "/socket"})
	})
	mux.HandleFunc("/socket", func(w http.ResponseWriter, r *http.Request) {
		conn, e := websocket.Accept(w, r, nil)
		if e != nil {
			return
		}
		sockets <- conn
		<-r.Context().Done()
		conn.CloseNow()
	})
	mux.HandleFunc("/agents.sessions.setStatus", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(map[string]any{"ok": true}) })
	mux.HandleFunc("/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		posts = append(posts, body)
		n := len(posts)
		mu.Unlock()
		if n == 1 {
			w.Write([]byte("ambiguous-response"))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "posted-2"})
	})
	mux.HandleFunc("/chat.postEphemeral", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		posts = append(posts, body)
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "message_ts": "ephemeral-stop"})
	})
	ledgerPath := filepath.Join(root, "slack.sqlite")
	cfg := slack.Config{BotToken: "synthetic-bot", AppToken: "synthetic-app", OwnerUserID: "UOWNER", WorkspaceID: "TTEST", DBPath: ledgerPath, APIURL: server.URL + "/", HTTPClient: server.Client()}
	ledger, err := sql.Open("sqlite", ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	defer func() {
		if t.Failed() {
			for _, query := range []string{"SELECT seq,kind,state,error FROM inbox", "SELECT channel,thread,state,error FROM outbox"} {
				rows, e := ledger.Query(query)
				if e != nil {
					t.Log(e)
					continue
				}
				for rows.Next() {
					var a, b, c, d any
					if e = rows.Scan(&a, &b, &c, &d); e == nil {
						t.Logf("%s: %v %v %v %v", query, a, b, c, d)
					}
				}
				rows.Close()
			}
		}
	}()
	count := func(query string) int {
		var n int
		if e := ledger.QueryRow(query).Scan(&n); e != nil {
			return -1
		}
		return n
	}
	run := func() (*slack.Service, context.CancelFunc, chan error) {
		service, e := slack.New(cfg, runtime)
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		return service, cancel, done
	}
	service, cancel, done := run()
	defer func() { cancel(); service.Close() }()
	var conn *websocket.Conn
	select {
	case conn = <-sockets:
	case <-time.After(10 * time.Second):
		t.Fatal("socket did not open")
	}
	send := func(envelope, event, kind, ts string, text ...string) {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		message := `{"mode":"echo"}`
		if len(text) > 0 {
			message = text[0]
		}
		frame := map[string]any{"envelope_id": envelope, "type": "events_api", "payload": map[string]any{"team_id": "TTEST", "event_id": event, "event": map[string]any{"type": kind, "user": "UOWNER", "channel": "DTEST", "channel_type": "im", "ts": ts, "text": message}}}
		raw, _ := json.Marshal(frame)
		if e := conn.Write(ctx, websocket.MessageText, raw); e != nil {
			t.Fatal(e)
		}
		_, ack, e := conn.Read(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var receipt map[string]string
		if e = json.Unmarshal(ack, &receipt); e != nil || receipt["envelope_id"] != envelope {
			t.Fatalf("wrong ACK %s %v", ack, e)
		}
		// A second SQLite connection observes each event receipt by ACK time.
		if count("SELECT count(*) FROM receipts") < 1 {
			t.Fatal("ACK preceded durable receipt")
		}
	}
	send("env-1", "event-1", "message", "1.001")
	send("env-duplicate", "event-1", "message", "1.001")
	send("env-physical", "event-physical", "app_mention", "1.001")
	// This case exercises separate-turn continuity. In-flight coalescing is tested
	// with controlled provider boundaries in steering_integration_test.go.
	eventually(t, func() bool {
		return count("SELECT count(*) FROM inbox WHERE state='done'") == 1 && count("SELECT count(*) FROM outbox WHERE state='unknown'") == 1
	})
	send("env-2", "event-2", "message", "2.001")
	eventually(t, func() bool {
		return count("SELECT count(*) FROM inbox WHERE state='done'") == 2 && count("SELECT count(*) FROM outbox WHERE state='unknown'") == 1 && count("SELECT count(*) FROM outbox WHERE state='accepted'") == 1
	})
	mu.Lock()
	copyPosts := append([]map[string]any(nil), posts...)
	mu.Unlock()
	if len(copyPosts) != 2 {
		t.Fatalf("duplicate execution or send: %d", len(copyPosts))
	}
	for i, post := range copyPosts {
		_, threaded := post["thread_ts"]
		if post["channel"] != "DTEST" || threaded {
			t.Fatalf("unstable destination: %+v", post)
		}
		var answer struct {
			UserCount int `json:"userCount"`
		}
		if e := json.Unmarshal([]byte(post["markdown_text"].(string)), &answer); e != nil || answer.UserCount != i+1 {
			t.Fatalf("DM continuity lost: %+v %v", answer, e)
		}
	}
	if count("SELECT count(*) FROM routes") != 1 || count("SELECT count(*) FROM inbox") != 2 {
		t.Fatal("physical dedup or continuous route failed")
	}
	var conversation string
	if err = ledger.QueryRow("SELECT conversation FROM routes").Scan(&conversation); err != nil {
		t.Fatal(err)
	}
	scheduler, err := tasks.Open(tasks.Config{Path: filepath.Join(root, "tasks.sqlite"), Engine: runtime, Workers: 1, PollInterval: 5 * time.Millisecond, Deliver: func(ctx context.Context, d tasks.Delivery) error {
		if d.Destination != "synthetic-bound-slack-route" {
			return fmt.Errorf("scheduled destination changed: %s", d.Destination)
		}
		return service.Enqueue(ctx, d.ConversationID, d.Text, d.ID)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	scheduled, err := scheduler.Schedule(context.Background(), tasks.JobSpec{Name: "synthetic-slack-job", Kind: "once", Timezone: "UTC", At: time.Now(), ConversationID: conversation, Destination: "synthetic-bound-slack-route", Prompt: `{"mode":"echo"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err = scheduler.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		runs, e := scheduler.Occurrences(context.Background(), scheduled.ID)
		// A job turn is a host event: its final text is not delivered; slack.reply uses Enqueue.
		return e == nil && len(runs) == 1 && runs[0].Status == "completed" && runs[0].DeliveryStatus == ""
	})
	runs, err := scheduler.Occurrences(context.Background(), scheduled.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = service.Enqueue(context.Background(), conversation, runs[0].Result, runs[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool { return count("SELECT count(*) FROM outbox WHERE state='accepted'") == 2 })
	mu.Lock()
	proactive := posts[len(posts)-1]
	proactiveCount := len(posts)
	mu.Unlock()
	_, proactiveThreaded := proactive["thread_ts"]
	if proactiveCount != 3 || proactiveThreaded {
		t.Fatalf("scheduled proactive anchor/dedup failed: %+v count=%d", proactive, proactiveCount)
	}
	var scheduledAnswer struct {
		UserCount int `json:"userCount"`
	}
	if err = json.Unmarshal([]byte(proactive["markdown_text"].(string)), &scheduledAnswer); err != nil || scheduledAnswer.UserCount != 3 {
		t.Fatalf("scheduled job did not continue conversation: %+v %v", scheduledAnswer, err)
	}
	// A host-event turn reaches Slack only through stead.slack.reply: kernel call ->
	// engine -> host -> outbox. The turn's own final text is not posted.
	h := &host.Host{Home: root, Engine: runtime, Store: db, Tasks: scheduler, SlackDeliver: service.Enqueue}
	defer h.Close()
	runtime.Slack = h.Slack
	event, err := scheduler.Enqueue(context.Background(), conversation, "synthetic-bash-done", `{"mode":"tool","code":"import stead; stead.slack.reply('reply from host event'); stead.slack.reply('reply from host event')"}`, store.Source{Kind: "host", Event: "bash-done"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		a, e := scheduler.Admission(context.Background(), event.ID)
		return e == nil && a.Status == "completed"
	})
	eventually(t, func() bool { return count("SELECT count(*) FROM outbox WHERE state='accepted'") == 3 })
	mu.Lock()
	replyPosts := append([]map[string]any(nil), posts...)
	mu.Unlock()
	if len(replyPosts) != 4 || replyPosts[3]["markdown_text"] != "reply from host event" {
		t.Fatalf("slack.reply not posted exactly once: %+v", replyPosts)
	}
	// An owner Slack message that arrives while a host-event run holds the
	// conversation still gets its own answer posted; the host-event final does not.
	hostReady, hostGate := filepath.Join(root, "host-event-ready"), filepath.Join(root, "host-event-gate")
	busy, err := scheduler.Enqueue(context.Background(), conversation, "synthetic-busy", fmt.Sprintf(`{"mode":"tool","ready":%q,"code":"import os, time\nwhile not os.path.exists('%s'): time.sleep(0.01)"}`, hostReady, hostGate), store.Source{Kind: "host", Event: "bash-done"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { _, e := os.Stat(hostReady); return e == nil })
	send("env-during-host", "event-during-host", "message", "2.500")
	if err = os.WriteFile(hostGate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		a, e := scheduler.Admission(context.Background(), busy.ID)
		return e == nil && a.Status == "completed" && count("SELECT count(*) FROM outbox WHERE state='accepted'") == 4
	})
	mu.Lock()
	ownerPost := posts[len(posts)-1]
	ownerPosts := len(posts)
	mu.Unlock()
	var ownerAnswer struct {
		Fixture string `json:"fixture"`
	}
	if err = json.Unmarshal([]byte(ownerPost["markdown_text"].(string)), &ownerAnswer); err != nil || ownerPosts != 5 || ownerAnswer.Fixture != "echo" {
		t.Fatalf("owner answer during host-event run: posts=%d %+v %v", ownerPosts, ownerPost, err)
	}
	if err = scheduler.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(root, "slack-cancel-ready")
	send("env-blocked", "event-blocked", "message", "3.001", fmt.Sprintf(`{"mode":"wait","ready":%q}`, ready))
	eventually(t, func() bool { _, e := os.Stat(ready); return e == nil })
	send("env-queued", "event-queued", "message", "4.001")
	var routeID string
	if err = ledger.QueryRow("SELECT id FROM routes").Scan(&routeID); err != nil {
		t.Fatal(err)
	}
	control := map[string]any{"envelope_id": "env-stop", "type": "slash_commands", "payload": map[string]any{"team_id": "TTEST", "user_id": "UOWNER", "channel_id": "DTEST", "command": "/stead", "trigger_id": "stop-trigger", "text": "stop " + routeID}}
	raw, _ := json.Marshal(control)
	controlCtx, controlCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err = conn.Write(controlCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err = conn.Read(controlCtx); err != nil {
		t.Fatal(err)
	}
	controlCancel()
	eventually(t, func() bool {
		return count("SELECT count(*) FROM inbox WHERE state='cancelled'") == 2 && count("SELECT count(*) FROM outbox WHERE state='accepted'") == 5
	})
	mu.Lock()
	stoppedPosts := len(posts)
	stopReply := posts[len(posts)-1]["text"].(string)
	mu.Unlock()
	if stoppedPosts != 6 || !strings.Contains(stopReply, "Stopped current and queued work") {
		t.Fatalf("wrong stop delivery: posts=%d reply=%q", stoppedPosts, stopReply)
	}
	if count("SELECT count(*) FROM outbox WHERE text LIKE '%Execution failed%'") != 0 {
		t.Fatal("cancelled foreground delivered a late failure answer")
	}
	cancel()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if e := service.Close(); e != nil {
		t.Fatal(e)
	}
	service, cancel, done = run()
	select {
	case conn = <-sockets:
	case <-time.After(10 * time.Second):
		t.Fatal("restart socket did not open")
	}
	send("env-after-restart", "event-1", "message", "1.001")
	cancel()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	postCount := len(posts)
	mu.Unlock()
	if postCount != 6 || count("SELECT count(*) FROM outbox WHERE state='unknown'") != 1 {
		t.Fatal("unknown send retried after restart")
	}
}
