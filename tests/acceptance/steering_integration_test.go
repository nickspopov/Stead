package acceptance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/slack"
)

type steeringProvider func(context.Context, provider.Request) (provider.Result, error)

func (f steeringProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	return f(ctx, r)
}
func steeringAnswer(r provider.Request) provider.Result {
	var texts []string
	for _, m := range r.Messages {
		if m.Role == "user" {
			texts = append(texts, m.Text)
		}
	}
	return provider.Result{Text: strings.Join(texts, " + ")}
}

type steeringWire struct {
	t       *testing.T
	cfg     slack.Config
	service *slack.Service
	cancel  context.CancelFunc
	done    chan error
	sockets chan *websocket.Conn
	conn    *websocket.Conn
	ledger  *sql.DB
	mu      sync.Mutex
	calls   map[string][]map[string]any
}

func newSteeringWire(t *testing.T, dir string, h slack.Handler) *steeringWire {
	t.Helper()
	f := &steeringWire{t: t, sockets: make(chan *websocket.Conn, 4), calls: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	mux.HandleFunc("/apps.connections.open", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(server.URL, "http") + "/socket"})
	})
	mux.HandleFunc("/socket", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		f.sockets <- c
		<-r.Context().Done()
		c.CloseNow()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/")
		f.mu.Lock()
		f.calls[method] = append(f.calls[method], body)
		n := len(f.calls[method])
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": fmt.Sprintf("posted-%d", n), "message_ts": fmt.Sprintf("posted-%d", n)})
	})
	f.cfg = slack.Config{BotToken: "synthetic-bot", AppToken: "synthetic-app", OwnerUserID: "UOWNER", WorkspaceID: "TTEST", DBPath: filepath.Join(dir, "steering-slack.sqlite"), APIURL: server.URL + "/", HTTPClient: server.Client(), NativeStreaming: true}
	var err error
	f.ledger, err = sql.Open("sqlite", f.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.stop(); f.ledger.Close(); server.Close() })
	f.start(h)
	return f
}
func (f *steeringWire) start(h slack.Handler) {
	f.t.Helper()
	var err error
	f.service, err = slack.New(f.cfg, h)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.done = make(chan error, 1)
	go func() { f.done <- f.service.Run(ctx) }()
	select {
	case f.conn = <-f.sockets:
	case <-time.After(10 * time.Second):
		f.t.Fatal("socket did not open")
	}
}
func (f *steeringWire) stop() {
	if f.cancel == nil {
		return
	}
	f.cancel()
	select {
	case err := <-f.done:
		if err != nil {
			f.t.Error(err)
		}
	case <-time.After(10 * time.Second):
		f.t.Error("Slack shutdown blocked")
	}
	if err := f.service.Close(); err != nil {
		f.t.Error(err)
	}
	f.cancel = nil
}
func (f *steeringWire) send(id, channel, thread, kind, text string) {
	f.t.Helper()
	eventType, channelType := "message", "im"
	if !strings.HasPrefix(channel, "D") {
		channelType = "channel"
	}
	if kind == "mention" {
		eventType = "app_mention"
	}
	payload := map[string]any{"team_id": "TTEST", "event_id": "event-" + id, "event": map[string]any{"type": eventType, "user": "UOWNER", "channel": channel, "channel_type": channelType, "ts": id, "thread_ts": thread, "text": text}}
	envelopeType := "events_api"
	if kind == "stop" {
		envelopeType = "slash_commands"
		payload = map[string]any{"team_id": "TTEST", "user_id": "UOWNER", "channel_id": channel, "command": "/stead", "trigger_id": "stop-" + id, "text": text}
	}
	raw, _ := json.Marshal(map[string]any{"envelope_id": "envelope-" + id, "type": envelopeType, "payload": payload})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		f.t.Fatal(err)
	}
	_, ack, err := f.conn.Read(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	var received map[string]any
	if json.Unmarshal(ack, &received) != nil || received["envelope_id"] != "envelope-"+id {
		f.t.Fatalf("wrong ACK: %s", ack)
	}
}
func (f *steeringWire) count(query string) int {
	var n int
	if err := f.ledger.QueryRow(query).Scan(&n); err != nil {
		return -1
	}
	return n
}
func (f *steeringWire) query(query string) string {
	f.t.Helper()
	var s string
	if err := f.ledger.QueryRow(query).Scan(&s); err != nil {
		f.t.Fatal(err)
	}
	return s
}
func (f *steeringWire) get(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.calls[method]...)
}
func steeringSignal(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal("controlled provider boundary not reached")
	}
}
func steeringHistory(t *testing.T, e *engine.Engine, f *steeringWire) []provider.Message {
	t.Helper()
	id := f.query("SELECT conversation FROM routes ORDER BY rowid LIMIT 1")
	history, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]provider.Message, len(history))
	for i, m := range history {
		out[i] = provider.Message{Role: m.Role, Text: m.Text, ToolCallID: m.ToolCallID}
	}
	return out
}

func (f *steeringWire) awaitSteer() {
	f.t.Helper()
	eventually(f.t, func() bool {
		return f.count("SELECT count(*) FROM inbox WHERE state='pending' AND kind='message'") == 1 && f.count("SELECT count(*) FROM receipts") == 2
	})
}

func TestSlackSteeringInFlightProviderOneRootFinal(t *testing.T) {
	runtime, _, dir := taskRuntime(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls int
	runtime.Provider = steeringProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return provider.Result{}, ctx.Err()
			}
		}
		return steeringAnswer(r), nil
	})
	f := newSteeringWire(t, dir, runtime)
	f.send("1.001", "DTEST", "", "message", "first instruction")
	steeringSignal(t, entered)
	f.send("2.001", "DTEST", "1.001", "message", "second instruction")
	f.awaitSteer()
	close(release)
	eventually(t, func() bool {
		return f.count("SELECT count(*) FROM inbox WHERE state='done'") == 2 && f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 1
	})
	got := f.get("chat.postMessage")
	if len(got) != 1 || got[0]["markdown_text"] != "[Slack: DM]\nfirst instruction + [Slack: DM]\nsecond instruction" {
		t.Fatalf("steer did not produce one revised answer: %+v", got)
	}
	if _, exists := got[0]["thread_ts"]; exists {
		t.Fatalf("DM answer threaded: %+v", got[0])
	}
	if len(f.get("chat.startStream")) != 0 {
		t.Fatal("Working draft/native stream was started")
	}
	if len(f.get("agents.sessions.setStatus")) < 2 {
		t.Fatal("native status was lost")
	}
	history := steeringHistory(t, runtime, f)
	var users, finals int
	for _, m := range history {
		if m.Role == "user" {
			users++
		}
		if m.Role == "assistant" && m.ToolCallID == "" {
			finals++
		}
	}
	if users != 2 || finals != 1 || f.count("SELECT count(*) FROM routes") != 1 {
		t.Fatalf("history/route split: users=%d finals=%d", users, finals)
	}
	// Every admitted transport identity resolves to the same authoritative final.
	for _, seq := range []int{1, 2} {
		key := f.query(fmt.Sprintf("SELECT 'slack:' || value || ':%d' FROM transport_metadata WHERE key='ledger_id'", seq))
		answer, ok, err := runtime.CompletedResponse(context.Background(), key)
		if err != nil || !ok || answer != got[0]["markdown_text"] {
			t.Fatalf("receipt %d has no shared final: %q %t %v", seq, answer, ok, err)
		}
	}
}

func TestSlackSteeringPythonBatchIsNotInterruptedOrReplayed(t *testing.T) {
	runtime, _, dir := taskRuntime(t)
	ready, release, effects := filepath.Join(dir, "python-ready"), filepath.Join(dir, "python-release"), filepath.Join(dir, "effects")
	calls := 0
	runtime.Provider = steeringProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls != 1 {
			return steeringAnswer(r), nil
		}
		first := fmt.Sprintf("from pathlib import Path\nimport time\np=Path(%q)\np.write_text(p.read_text()+'A' if p.exists() else 'A')\nPath(%q).touch()\nwhile not Path(%q).exists():\n    time.sleep(0.01)\n", effects, ready, release)
		second := fmt.Sprintf("p=Path(%q)\np.write_text(p.read_text()+'B')\np.read_text()", effects)
		a, _ := json.Marshal(map[string]string{"code": first})
		b, _ := json.Marshal(map[string]string{"code": second})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "batch-a", Name: "python_repl", Arguments: a}, {ID: "batch-b", Name: "python_repl", Arguments: b}}}, nil
	})
	f := newSteeringWire(t, dir, runtime)
	f.send("1.001", "DTEST", "", "message", "run whole batch")
	eventually(t, func() bool { _, err := os.Stat(ready); return err == nil })
	f.send("2.001", "DTEST", "", "message", "include this steering instruction")
	f.awaitSteer()
	if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 1 })
	data, err := os.ReadFile(effects)
	if err != nil || string(data) != "AB" {
		t.Fatalf("batch interrupted/replayed: %q %v", data, err)
	}
	history := steeringHistory(t, runtime, f)
	var toolIDs []string
	steerIndex, lastTool := -1, -1
	for i, m := range history {
		if m.Role == "tool" {
			toolIDs = append(toolIDs, m.ToolCallID)
			lastTool = i
		}
		if m.Role == "user" && m.Text == "[Slack: DM]\ninclude this steering instruction" {
			steerIndex = i
		}
	}
	if strings.Join(toolIDs, ",") != "batch-a,batch-b" || steerIndex <= lastTool {
		t.Fatalf("steer split unresolved batch: ids=%v steer=%d tool=%d history=%+v", toolIDs, steerIndex, lastTool, history)
	}
	got := f.get("chat.postMessage")
	if len(got) != 1 || !strings.Contains(got[0]["markdown_text"].(string), "include this steering instruction") {
		t.Fatalf("missing final steering: %+v", got)
	}
}

func TestSlackSteeringStopCancelsAllAdmittedReceipts(t *testing.T) {
	for _, mode := range []string{"slash", "public"} {
		t.Run(mode, func(t *testing.T) {
			runtime, _, dir := taskRuntime(t)
			entered, release, admitted := make(chan struct{}), make(chan struct{}), make(chan struct{})
			calls := 0
			runtime.Provider = steeringProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) {
				calls++
				if calls == 1 {
					close(entered)
					select {
					case <-release:
						return steeringAnswer(r), nil
					case <-ctx.Done():
						return provider.Result{}, ctx.Err()
					}
				}
				close(admitted)
				<-ctx.Done()
				return provider.Result{}, ctx.Err()
			})
			f := newSteeringWire(t, dir, runtime)
			f.send("1.001", "DTEST", "", "message", "first blocked")
			steeringSignal(t, entered)
			f.send("2.001", "DTEST", "1.001", "message", "second admitted")
			f.awaitSteer()
			close(release)
			steeringSignal(t, admitted)
			wantOutbox := 0
			if mode == "slash" {
				route := f.query("SELECT id FROM routes LIMIT 1")
				f.send("3.001", "DTEST", "", "stop", "stop "+route)
				wantOutbox = 1
			} else {
				conversation := f.query("SELECT conversation FROM routes LIMIT 1")
				if err := f.service.Stop(conversation); err != nil {
					t.Fatal(err)
				}
			}
			eventually(t, func() bool {
				return f.count("SELECT count(*) FROM inbox WHERE state='cancelled'") == 2 && f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == wantOutbox
			})
			if got := f.get("chat.postMessage"); len(got) != 0 {
				t.Fatalf("late final after stop: %+v", got)
			}
			if f.count("SELECT count(*) FROM outbox WHERE text LIKE '%Execution failed%'") != 0 {
				t.Fatal("cancellation became misleading failure answer")
			}
			for _, seq := range []int{1, 2} {
				key := f.query(fmt.Sprintf("SELECT 'slack:' || value || ':%d' FROM transport_metadata WHERE key='ledger_id'", seq))
				_, ok, err := runtime.CompletedResponse(context.Background(), key)
				if err != nil || ok {
					t.Fatalf("cancelled input %d completed: %t %v", seq, ok, err)
				}
			}
		})
	}
}

// Block only after the real engine's durable terminal transaction. This exposes
// the cross-database crash gap without forging run history or replaying a cell.
type steeringCommitGap struct {
	*engine.Engine
	committed chan struct{}
	once      sync.Once
}

func (h *steeringCommitGap) RespondInput(ctx context.Context, id, key, text string) (string, error) {
	answer, err := h.Engine.RespondInput(ctx, id, key, text)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}
func (h *steeringCommitGap) RespondInputWithAttachments(ctx context.Context, id, key, text string, attachments []slack.Attachment) (string, error) {
	answer, err := h.Engine.RespondInputWithAttachments(ctx, id, key, text, attachments)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}

func (h *steeringCommitGap) RespondSteered(ctx context.Context, id, key, text string, attachments []slack.Attachment, next func(context.Context, bool) ([]slack.SteeringInput, error)) (string, error) {
	answer, err := h.Engine.RespondSteered(ctx, id, key, text, attachments, next)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}

func TestSlackSteeringCrashRecoversOneSharedFinal(t *testing.T) {
	runtime, _, dir := taskRuntime(t)
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	runtime.Provider = steeringProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return provider.Result{}, ctx.Err()
			}
		}
		return steeringAnswer(r), nil
	})
	h := &steeringCommitGap{Engine: runtime, committed: make(chan struct{})}
	f := newSteeringWire(t, dir, h)
	f.send("1.001", "DTEST", "", "message", "first before crash")
	steeringSignal(t, entered)
	f.send("2.001", "DTEST", "", "message", "second before crash")
	f.awaitSteer()
	close(release)
	steeringSignal(t, h.committed)
	if f.count("SELECT count(*) FROM outbox") != 0 {
		t.Fatal("did not expose commit-to-outbox crash gap")
	}
	before := steeringHistory(t, runtime, f)
	f.stop()
	f.start(runtime)
	eventually(t, func() bool {
		return f.count("SELECT count(*) FROM inbox WHERE state='done'") == 2 && f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 1
	})
	after := steeringHistory(t, runtime, f)
	if len(after) != len(before) {
		t.Fatalf("recovery reran engine: before=%d after=%d", len(before), len(after))
	}
	got := f.get("chat.postMessage")
	if len(got) != 1 || got[0]["markdown_text"] != "[Slack: DM]\nfirst before crash + [Slack: DM]\nsecond before crash" {
		t.Fatalf("recovered duplicate/stale final: %+v", got)
	}
	f.send("1.001", "DTEST", "", "message", "first before crash")
	if f.count("SELECT count(*) FROM outbox") != 1 {
		t.Fatal("duplicate redelivery created another outbox")
	}
}

type steeringFinalCutoff struct {
	*engine.Engine
	cutoff, release chan struct{}
	once            sync.Once
}

func (h *steeringFinalCutoff) RespondSteered(ctx context.Context, id, key, text string, attachments []slack.Attachment, next func(context.Context, bool) ([]slack.SteeringInput, error)) (string, error) {
	return h.Engine.RespondSteered(ctx, id, key, text, attachments, func(ctx context.Context, final bool) ([]slack.SteeringInput, error) {
		inputs, err := next(ctx, final)
		if err == nil && final && len(inputs) == 0 {
			h.once.Do(func() {
				close(h.cutoff)
				select {
				case <-h.release:
				case <-ctx.Done():
				}
			})
		}
		return inputs, err
	})
}

func TestSlackSteeringFinalCutoffQueuesNextTurnAndPreservesChannelThread(t *testing.T) {
	runtime, _, dir := taskRuntime(t)
	runtime.Provider = steeringProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) { return steeringAnswer(r), nil })
	h := &steeringFinalCutoff{Engine: runtime, cutoff: make(chan struct{}), release: make(chan struct{})}
	f := newSteeringWire(t, dir, h)
	f.send("1.001", "DTEST", "", "message", "already committed")
	steeringSignal(t, h.cutoff)
	f.send("2.001", "DTEST", "", "message", "arrived after final cutoff")
	if f.count("SELECT count(*) FROM inbox WHERE state='pending'") != 1 {
		t.Fatal("post-cutoff input was falsely admitted")
	}
	close(h.release)
	eventually(t, func() bool { return f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 2 })
	got := f.get("chat.postMessage")
	if len(got) != 2 || got[0]["markdown_text"] != "[Slack: DM]\nalready committed" || got[1]["markdown_text"] != "[Slack: DM]\nalready committed + [Slack: DM]\narrived after final cutoff" {
		t.Fatalf("dishonest cutoff response: %+v", got)
	}
	for _, p := range got {
		if _, exists := p["thread_ts"]; exists {
			t.Fatalf("root DM lost after recovery: %+v", p)
		}
	}
	f.send("3.001", "CTEST", "", "mention", "channel request")
	eventually(t, func() bool { return f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 3 })
	f.send("4.001", "CTEST", "3.001", "message", "channel continuation")
	eventually(t, func() bool { return f.count("SELECT count(*) FROM outbox WHERE state='accepted'") == 4 })
	got = f.get("chat.postMessage")
	// The fake serves neither conversations.info nor conversations.replies: ID-only header, history note.
	channelHeader := "[Slack: CTEST, thread 3.001, from <@UOWNER> (owner)]\n"
	if len(got) != 4 || got[2]["thread_ts"] != "3.001" || got[3]["thread_ts"] != "3.001" || got[3]["markdown_text"] != channelHeader+"channel request + (thread history unavailable: http_400)\n"+channelHeader+"channel continuation" {
		t.Fatalf("channel thread semantics changed: %+v", got)
	}
}
