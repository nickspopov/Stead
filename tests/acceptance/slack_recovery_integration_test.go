package acceptance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/slack"
)

// The real engine commits its completed run, then this boundary blocks before
// the connector can create its outbox. Cancellation simulates the host dying in
// that cross-database gap, without injecting synthetic engine history.
type committedBeforeConnector struct {
	*engine.Engine
	once      sync.Once
	committed chan struct{}
}

func (h *committedBeforeConnector) RespondInput(ctx context.Context, id, key, text string) (string, error) {
	answer, err := h.Engine.RespondInput(ctx, id, key, text)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}
func (h *committedBeforeConnector) RespondInputWithAttachments(ctx context.Context, id, key, text string, attachments []slack.Attachment) (string, error) {
	answer, err := h.Engine.RespondInputWithAttachments(ctx, id, key, text, attachments)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}

func (h *committedBeforeConnector) RespondSteered(ctx context.Context, id, key, text string, attachments []slack.Attachment, next func(context.Context, bool) ([]slack.SteeringInput, error)) (string, error) {
	answer, err := h.Engine.RespondSteered(ctx, id, key, text, attachments, next)
	if err != nil {
		return "", err
	}
	h.once.Do(func() { close(h.committed) })
	<-ctx.Done()
	return answer, ctx.Err()
}

func TestSlackRecoversCommittedFinalWithoutEngineReplay(t *testing.T) {
	ctx := context.Background()
	runtime, history, root := taskRuntime(t)
	handler := &committedBeforeConnector{Engine: runtime, committed: make(chan struct{})}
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
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "ts": "recovered-final"})
	})
	ledgerPath := filepath.Join(root, "slack.sqlite")
	cfg := slack.Config{BotToken: "synthetic-bot", AppToken: "synthetic-app", OwnerUserID: "UOWNER", WorkspaceID: "TTEST", DBPath: ledgerPath, APIURL: server.URL + "/", HTTPClient: server.Client()}
	service, err := slack.New(cfg, handler)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- service.Run(runCtx) }()
	var conn *websocket.Conn
	select {
	case conn = <-sockets:
	case <-time.After(10 * time.Second):
		t.Fatal("socket did not open")
	}
	frame := map[string]any{"envelope_id": "gap-envelope", "type": "events_api", "payload": map[string]any{"team_id": "TTEST", "event_id": "gap-event", "event": map[string]any{"type": "message", "user": "UOWNER", "channel": "DTEST", "channel_type": "im", "ts": "1.001", "text": `{"mode":"tool","code":"counter = 1; counter"}`}}}
	raw, _ := json.Marshal(frame)
	wireCtx, wireCancel := context.WithTimeout(ctx, 5*time.Second)
	if err = conn.Write(wireCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err = conn.Read(wireCtx); err != nil {
		t.Fatal(err)
	}
	wireCancel()
	select {
	case <-handler.committed:
	case <-time.After(10 * time.Second):
		t.Fatal("engine did not commit")
	}
	ledger, err := sql.Open("sqlite", ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	var inputKey, conversation string
	if err = ledger.QueryRow("SELECT 'slack:' || value || ':1' FROM transport_metadata WHERE key='ledger_id'").Scan(&inputKey); err != nil {
		t.Fatal(err)
	}
	answer, completed, err := history.CompletedResponse(ctx, inputKey)
	if err != nil || !completed {
		t.Fatalf("real engine final not durable: complete=%t err=%v", completed, err)
	}
	if err = ledger.QueryRow("SELECT conversation FROM routes").Scan(&conversation); err != nil {
		t.Fatal(err)
	}
	before, err := history.Messages(ctx, conversation)
	if err != nil {
		t.Fatal(err)
	}
	var outboxBefore int
	if err = ledger.QueryRow("SELECT count(*) FROM outbox").Scan(&outboxBefore); err != nil || outboxBefore != 0 {
		t.Fatalf("gap was not injected: outbox=%d %v", outboxBefore, err)
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	// New service starts on the same ledgers. It must read the final receipt,
	// never call RespondInput again or silently repeat the Python cell.
	service, err = slack.New(cfg, handler)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	runCtx, cancel = context.WithCancel(ctx)
	defer cancel()
	done = make(chan error, 1)
	go func() { done <- service.Run(runCtx) }()
	eventually(t, func() bool {
		var n int
		e := ledger.QueryRow("SELECT count(*) FROM outbox WHERE state='accepted'").Scan(&n)
		return e == nil && n == 1
	})
	after, err := history.Messages(ctx, conversation)
	if err != nil || len(after) != len(before) {
		t.Fatalf("recovery reran engine: before=%d after=%d err=%v", len(before), len(after), err)
	}
	mu.Lock()
	got := append([]map[string]any(nil), posts...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("wrong recovered delivery count: %+v", got)
	}
	_, threaded := got[0]["thread_ts"]
	if got[0]["markdown_text"] != answer || got[0]["channel"] != "DTEST" || threaded {
		t.Fatalf("wrong recovered delivery: %+v", got)
	}
	var inboxState string
	if err = ledger.QueryRow("SELECT state FROM inbox WHERE seq=1").Scan(&inboxState); err != nil || inboxState != "done" {
		t.Fatalf("recovered inbox not terminal: %s %v", inboxState, err)
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
