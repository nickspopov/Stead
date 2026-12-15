package slack

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nickspopov/stead/internal/hostfiles"
	"golang.org/x/sys/unix"
)

type testHandler struct {
	mu      sync.Mutex
	created int
	calls   []string
	respond func(context.Context, string, string) (string, error)
	cancels int
}

func (h *testHandler) StartConversation(context.Context) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.created++
	return fmt.Sprintf("conversation-%d", h.created), nil
}
func (h *testHandler) Respond(ctx context.Context, id, text string) (string, error) {
	h.mu.Lock()
	h.calls = append(h.calls, id+":"+text)
	fn := h.respond
	h.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, text)
	}
	return "answer:" + text, nil
}
func (h *testHandler) Cancel(string) error { h.mu.Lock(); h.cancels++; h.mu.Unlock(); return nil }
func newTestService(t *testing.T, h *testHandler, api string) *Service {
	t.Helper()
	s, err := New(Config{BotToken: "test-bot-secret", AppToken: "test-app-secret", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(t.TempDir(), "slack.sqlite"), APIURL: api}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func event(id, ts, thread, text string) inbound {
	return inbound{Kind: "message", EventID: id, Workspace: "TOWNER", User: "UOWNER", Channel: "D123", TS: ts, Thread: thread, Text: text, Direct: true}
}
func accept(t *testing.T, s *Service, e inbound) {
	t.Helper()
	resident, err := s.resident(context.Background())
	if err == nil {
		_, err = s.ledger.accept(context.Background(), e, resident)
	}
	if err != nil {
		t.Fatal(err)
	}
}
func eventually(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}
func apiFixture(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true,"ts":"900.1"}`)
	}))
	t.Cleanup(server.Close)
	return server
}
func countState(t *testing.T, l *ledger, table, state string) int {
	t.Helper()
	var n int
	if err := l.db.QueryRow("SELECT count(*) FROM "+table+" WHERE state=?", state).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLedgerDedupPhysicalAndDelivery(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("event-1", "100.1", "", "hello")
	e.Files = []Attachment{{ID: "F1", Name: "data.txt"}}
	accept(t, s, e)
	accept(t, s, e)
	mention := e
	mention.Kind = "mention"
	mention.EventID = "event-2"
	mention.Files = nil
	accept(t, s, mention)
	q, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if q.Event.Kind != "mention" || len(q.Event.Files) != 1 {
		t.Fatalf("lost mention/file enrichment: %+v", q)
	}
	var n int
	s.ledger.db.QueryRow(`SELECT count(*) FROM inbox`).Scan(&n)
	if n != 1 {
		t.Fatalf("physical dedup count %d", n)
	}
	if _, err = s.ledger.claim(ctx, q, route{ID: "route-1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.finish(ctx, q, "answer", true); err != nil {
		t.Fatal(err)
	}
	mention.EventID = "event-3"
	accept(t, s, mention)
	if _, err = s.ledger.next(ctx, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("terminal duplicate dispatched: %v", err)
	}
}
func TestLedgerRecoveryAndExclusiveOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slack.sqlite")
	l, err := openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := openLedger(path); err == nil {
		second.close()
		t.Fatal("allowed simultaneous ledger owner")
	}
	e := event("e1", "100", "", "one")
	if _, err = l.accept(context.Background(), e, residentState{}); err != nil {
		t.Fatal(err)
	}
	q, _ := l.next(context.Background(), false)
	l.claim(context.Background(), q, route{ID: "R"})
	l.db.Exec(`INSERT INTO outbox(id,channel,thread,text,state) VALUES('old','D123','100','answer','sending')`)
	if err = l.close(); err != nil {
		t.Fatal(err)
	}
	l, err = openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if countState(t, l, "inbox", "interrupted") != 1 || countState(t, l, "outbox", "unknown") != 1 {
		t.Fatal("restart state incorrect")
	}
	if _, err = l.next(context.Background(), false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("replayed interrupted run")
	}
	if _, err = l.outgoing(context.Background()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("retried ambiguous send")
	}
}
func TestContinuousDMAliasesAndExplicitNew(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	first := event("e1", "100", "", "first")
	old, err := s.resolve(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if old.Thread != "100" {
		t.Fatalf("canonical target should be first prompt, got %q", old.Thread)
	}
	s.ledger.bind(ctx, "TOWNER/D123/100", old)
	second, err := s.resolve(ctx, event("e2", "101", "", "second"))
	if err != nil || old.ID != second.ID {
		t.Fatal("top-level DM created new conversation")
	}
	reply, err := s.resolve(ctx, event("e3", "102", "100", "reply"))
	if err != nil || old.ID != reply.ID {
		t.Fatal("thread continuity failed")
	}
	cmd := inbound{Kind: "command", EventID: "slash/new1", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Direct: true, Text: "new dm"}
	accept(t, s, cmd)
	q, _ := s.ledger.next(ctx, true)
	text, err := s.control(ctx, &q)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.finish(ctx, q, text, false); err != nil {
		t.Fatal(err)
	}
	before, _ := s.ledger.byAlias(ctx, "TOWNER/D123/")
	if before.ID != old.ID {
		t.Fatal("switched alias before visible anchor was accepted")
	}
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.Thread != "" || d.User != "" {
		t.Fatal("new anchor must be visible root message")
	}
	if err = s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	after, _ := s.ledger.byAlias(ctx, "TOWNER/D123/")
	historical, _ := s.ledger.byAlias(ctx, "TOWNER/D123/100")
	anchor, _ := s.ledger.byAlias(ctx, "TOWNER/D123/200")
	if after.ID == old.ID || historical.ID != old.ID || anchor.ID != after.ID {
		t.Fatal("new changed historical binding or failed new alias")
	}
}
func TestCancelFencesLateOutputAndQueueButNotFuture(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	h := &testHandler{respond: func(ctx context.Context, id, text string) (string, error) {
		if text == "[Slack: DM]\none" {
			started <- struct{}{}
			<-release
			return "late answer", nil
		}
		return "new answer", nil
	}}
	s := newTestService(t, h, apiFixture(t).URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	accept(t, s, event("e1", "100", "", "one"))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("model did not start")
	}
	accept(t, s, event("e2", "101", "", "queued"))
	r, err := s.ledger.byAlias(ctx, "TOWNER/D123/")
	if err != nil {
		t.Fatal(err)
	}
	stop := inbound{Kind: "stop", EventID: "slash/stop1", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Text: "stop " + r.ID, Direct: true}
	accept(t, s, stop)
	q, _ := s.ledger.next(ctx, true)
	if _, err = s.control(ctx, &q); err != nil {
		t.Fatal(err)
	}
	accept(t, s, event("e3", "103", "", "future"))
	close(release)
	eventually(t, func() bool { return countState(t, s.ledger, "inbox", "done") == 1 })
	if n := countState(t, s.ledger, "inbox", "cancelled"); n != 2 {
		t.Fatalf("cancelled %d instead of active+queue", n)
	}
	var text string
	if err = s.ledger.db.QueryRow(`SELECT text FROM outbox`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "new answer" {
		t.Fatalf("late output escaped fencing: %q", text)
	}
	h.mu.Lock()
	calls := append([]string{}, h.calls...)
	h.mu.Unlock()
	if len(calls) != 2 || !strings.HasSuffix(calls[1], "\nfuture") {
		t.Fatalf("queue not cancelled: %v", calls)
	}
	cancel()
	<-done
}
func TestStopBeforeHandlerBeginsCancelsContext(t *testing.T) {
	// The turn child context exists before status HTTP. Stop during this window must fence Respond.
	statusStarted := make(chan struct{}, 1)
	releaseStatus := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statusStarted <- struct{}{}
		<-releaseStatus
		io.WriteString(w, `{"ok":true}`)
	}))
	defer api.Close()
	observed := make(chan error, 1)
	h := &testHandler{respond: func(ctx context.Context, id, text string) (string, error) { observed <- ctx.Err(); return "late", nil }}
	s := newTestService(t, h, api.URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	accept(t, s, event("e1", "100", "", "one"))
	<-statusStarted
	r, _ := s.ledger.byAlias(ctx, "TOWNER/D123/")
	if err := s.ledger.cancelRoute(ctx, r, "TOWNER", 999); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(r.Conversation); err != nil {
		t.Fatal(err)
	}
	close(releaseStatus)
	if err := <-observed; !errors.Is(err, context.Canceled) {
		t.Fatalf("handler started with uncancelled context: %v", err)
	}
	cancel()
	<-done
}
func TestNormalizeRejectsUnauthorizedAndEdits(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	raw := `{"envelope_id":"E","payload":{"team_id":"TOWNER","event_id":"EV","event":{"type":"message","user":"OTHER","channel":"D123","ts":"1","text":"secret"}}}`
	e, err := s.normalize([]byte(raw))
	if err != nil || e != nil {
		t.Fatal("accepted unauthorized user")
	}
	raw = strings.ReplaceAll(raw, `"OTHER"`, `"UOWNER"`)
	e, err = s.normalize([]byte(raw))
	if err != nil || e == nil {
		t.Fatal("rejected authorized user")
	}
	raw = strings.Replace(raw, `"type":"message"`, `"type":"message","subtype":"message_changed"`, 1)
	e, err = s.normalize([]byte(raw))
	if err != nil || e != nil {
		t.Fatal("edit started new turn")
	}
}
func TestNormalizeOwnerChannelMessageAddressedToOthers(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	plain := `{"envelope_id":"E","payload":{"team_id":"TOWNER","event_id":"EV","event":{"type":"message","user":"UOWNER","channel":"C1","thread_ts":"1","ts":"2","text":"hi"}}}`
	if e, err := s.normalize([]byte(plain)); err != nil || e == nil {
		t.Fatal("owner thread message rejected")
	}
	other := strings.Replace(plain, `"text":"hi"`, `"text":"<@UPEER> hi"`, 1)
	if e, err := s.normalize([]byte(other)); err != nil || e != nil {
		t.Fatal("owner message to another user woke the agent")
	}
	if e, err := s.normalize([]byte(strings.Replace(other, `"type":"message"`, `"type":"app_mention"`, 1))); err != nil || e == nil || e.Kind != "mention" {
		t.Fatal("owner app mention rejected")
	}
	if e, err := s.normalize([]byte(strings.Replace(other, `"C1"`, `"D1"`, 1))); err != nil || e == nil {
		t.Fatal("owner DM with a mention rejected")
	}
}
func TestNormalizePeerAgentMentionsAndDMsOnly(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	s.cfg.PeerUserIDs = []string{"UPEER"}
	mention := `{"envelope_id":"E","payload":{"team_id":"TOWNER","event_id":"EV","event":{"type":"app_mention","user":"UPEER","bot_id":"BPEER","channel":"C1","ts":"1","text":"hi"}}}`
	e, err := s.normalize([]byte(mention))
	if err != nil || e == nil || e.Kind != "mention" || !strings.HasPrefix(e.Text, "[Slack message from peer agent <@UPEER>, not the owner]") {
		t.Fatalf("peer mention not accepted with label: %+v %v", e, err)
	}
	dm := strings.Replace(mention, `"type":"app_mention","user":"UPEER","bot_id":"BPEER","channel":"C1"`, `"type":"message","user":"UPEER","bot_id":"BPEER","channel":"D9"`, 1)
	if e, err = s.normalize([]byte(dm)); err != nil || e == nil || !e.Direct {
		t.Fatal("peer DM rejected")
	}
	// The sender class travels beside the durable input key, which is the same for both.
	if !s.peer(*e) || s.peer(event("x", "1", "", "hi")) {
		t.Fatal("peer and owner events not told apart")
	}
	for _, raw := range []string{
		strings.Replace(mention, `"type":"app_mention"`, `"type":"message"`, 1),
		strings.Replace(mention, `"UPEER"`, `"UOTHER"`, 1),
		strings.Replace(mention, `"type":"app_mention"`, `"type":"app_mention","subtype":"message_changed"`, 1),
	} {
		if e, err = s.normalize([]byte(raw)); err != nil || e != nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
func TestOutboxRateLimitAndUnknownPolicy(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(503)
	}))
	defer api.Close()
	s := newTestService(t, &testHandler{}, api.URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.ledger.db.Exec(`INSERT INTO outbox(id,channel,thread,text) VALUES('one','D123','100','hello')`)
	done := make(chan error, 1)
	go func() { done <- s.deliver(ctx) }()
	eventually(t, func() bool { return countState(t, s.ledger, "outbox", "unknown") == 1 })
	cancel()
	<-done
	if n := calls.Load(); n != 2 {
		t.Fatalf("expected rate-limit retry then no unknown retry, got %d", n)
	}
	var reason string
	s.ledger.db.QueryRow(`SELECT error FROM outbox`).Scan(&reason)
	if strings.Contains(reason, "secret") {
		t.Fatal("credential leaked in ledger")
	}
}
func TestSocketAcknowledgesAfterReceiptBeforeModel(t *testing.T) {
	acked := make(chan struct{})
	blocked := make(chan struct{})
	var s *Service
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		raw := `{"type":"events_api","envelope_id":"socket-envelope","payload":{"team_id":"TOWNER","event_id":"event-ack","event":{"type":"message","user":"UOWNER","channel":"D123","channel_type":"im","ts":"100","text":"hello"}}}`
		if err = conn.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
			return
		}
		_, reply, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var m map[string]string
		json.Unmarshal(reply, &m)
		var n int
		s.ledger.db.QueryRow(`SELECT count(*) FROM receipts`).Scan(&n)
		if m["envelope_id"] == "socket-envelope" && n == 1 {
			close(acked)
		}
		<-blocked
	}))
	defer ws.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "apps.connections.open") {
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(ws.URL, "http")})
			return
		}
		io.WriteString(w, `{"ok":true,"ts":"900"}`)
	}))
	defer api.Close()
	s = newTestService(t, &testHandler{respond: func(ctx context.Context, id, text string) (string, error) { <-ctx.Done(); return "", ctx.Err() }}, api.URL+"/")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case <-acked:
	case <-time.After(3 * time.Second):
		t.Fatal("ACK not received after durable receipt")
	}
	cancel()
	close(blocked)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestProactiveDedupCanonicalAndArtifactRestriction(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	r, err := s.resolve(ctx, event("e1", "100", "", "one"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Enqueue(ctx, r.Conversation, "job output", "job-1/occurrence-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.Enqueue(ctx, r.Conversation, "job output", "job-1/occurrence-1"); err != nil {
		t.Fatal(err)
	}
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.Thread != "100" {
		t.Fatal("proactive output lost immutable anchor")
	}
	var n int
	s.ledger.db.QueryRow(`SELECT count(*) FROM outbox`).Scan(&n)
	if n != 1 {
		t.Fatalf("duplicate job output: %d", n)
	}
	if err = os.MkdirAll(s.cfg.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("never upload"), 0600)
	if err = s.SendFile(ctx, r.ID, outside, "bad"); err == nil {
		t.Fatal("allowed file outside artifacts")
	}
	link := filepath.Join(s.cfg.ArtifactDir, "link")
	os.Symlink(outside, link)
	if err = s.SendFile(ctx, r.ID, link, "bad"); err == nil {
		t.Fatal("allowed symlink escape")
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (fn roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func TestAttachmentRedirectDoesNotForwardBotToken(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	var downloadCalls int
	s.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/files.info":
			assertFilesInfoGET(t, r, "F123")
			return response(200, `{"ok":true,"file":{"id":"F123","name":"input.txt","mimetype":"text/plain","size":5,"url_private_download":"https://files.slack.com/private"}}`), nil
		case "/private":
			if r.Header.Get("Authorization") == "" {
				t.Error("missing initial bot authorization")
			}
			res := response(302, "")
			res.Header.Set("Location", "https://downloads.slack-edge.com/content")
			return res, nil
		case "/content":
			downloadCalls++
			if r.Header.Get("Authorization") != "" {
				t.Error("bot token forwarded across hosts")
			}
			res := response(302, "")
			res.Header.Set("Location", "https://downloads.slack-edge.com/final")
			return res, nil
		case "/final":
			if r.Header.Get("Authorization") != "" {
				t.Error("bot token reintroduced after cross-host redirect")
			}
			return response(200, "hello"), nil
		}
		return nil, errors.New("unexpected URL")
	})
	a, err := s.download(context.Background(), Attachment{ID: "F123"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.Path)
	if err != nil || string(data) != "hello" || downloadCalls != 1 {
		t.Fatalf("bad staged attachment: %+v %v", a, err)
	}
	if goruntime.GOOS == "darwin" {
		if n, err := unix.Getxattr(a.Path, hostfiles.QuarantineAttr, make([]byte, 64)); err != nil || n == 0 {
			t.Fatalf("staged Slack file not quarantined: %d %v", n, err)
		}
	}
}
func TestExternalFileUploadDurableAndTokenBoundary(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	ctx := context.Background()
	r, err := s.resolve(ctx, event("e1", "100", "", "one"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.cfg.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	// A binary PNG and reserved/Unicode filename catch byte-count and escaping errors.
	image := []byte("\x89\x50\x4e\x47\x0d\x0a\x1a\x0a\x00\x00\x00\x0d\x49\x48\x44\x52\x00\x00\x00\x01\x00\x00\x00\x01\x08\x04\x00\x00\x00\xb5\x1c\x0c\x02\x00\x00\x00\x0b\x49\x44\x41\x54\x78\xda\x63\xfc\xff\x1f\x00\x03\x03\x02\x00\xef\xa2\xa7\x5b\x00\x00\x00\x00\x49\x45\x4e\x44\xae\x42\x60\x82")
	path := filepath.Join(s.cfg.ArtifactDir, "result +&=?#é.png")
	if err := os.WriteFile(path, image, 0600); err != nil {
		t.Fatal(err)
	}
	var methods []string
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		methods = append(methods, req.URL.Path)
		switch req.URL.Path {
		case "/api/files.getUploadURLExternal":
			if req.Method != http.MethodPost || req.URL.RawQuery != "" {
				t.Error("upload URL request must be POST without query arguments")
			}
			if req.Header.Get("Authorization") != "Bearer test-bot-secret" || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Error("upload URL request must use bot authorization and form encoding")
			}
			body, err := io.ReadAll(req.Body)
			const want = "filename=result+%2B%26%3D%3F%23%C3%A9.png&length=68"
			if err != nil || string(body) != want || req.ContentLength != int64(len(want)) {
				t.Errorf("wrong upload URL wire arguments: %q, length=%d, err=%v", body, req.ContentLength, err)
			}
			return response(200, `{"ok":true,"file_id":"FNEW","upload_url":"https://files.slack.com/upload"}`), nil
		case "/upload":
			if req.Header.Get("Authorization") != "" {
				t.Error("bot token attached to capability upload URL")
			}
			if req.Method != http.MethodPost || req.URL.Host != "files.slack.com" || req.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("wrong binary upload request")
			}
			body, err := io.ReadAll(req.Body)
			if err != nil || !bytes.Equal(body, image) || req.ContentLength != int64(len(image)) {
				t.Errorf("uploaded bytes/length differ from PNG: length=%d, err=%v", req.ContentLength, err)
			}
			return response(200, "ok"), nil
		case "/api/files.completeUploadExternal":
			if req.Method != http.MethodPost || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "Bearer test-bot-secret" || req.Header.Get("Content-Type") != "application/json; charset=utf-8" {
				t.Error("upload completion must remain an authenticated JSON POST")
			}
			var p map[string]any
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			if _, exists := p["thread_ts"]; exists {
				t.Error("DM artifact must be delivered in the root")
			}
			if body, err := json.Marshal(p); err != nil || string(body) != `{"channel_id":"D123","files":[{"id":"FNEW","title":"Result"}]}` {
				t.Errorf("wrong completion arguments: %s, err=%v", body, err)
			}
			return response(200, `{"ok":true,"files":[{"id":"FNEW"}]}`), nil
		}
		return nil, errors.New("unexpected request")
	})
	if err := s.SendFile(ctx, r.ID, path, "Result"); err != nil {
		t.Fatal(err)
	}
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.upload(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if receipt != "file:FNEW" || strings.Join(methods, ",") != "/api/files.getUploadURLExternal,/upload,/api/files.completeUploadExternal" {
		t.Fatalf("bad receipt %q %v", receipt, methods)
	}
	if err = s.ledger.delivered(ctx, d.ID, "accepted", receipt, "", 0); err != nil {
		t.Fatal(err)
	}
}

func TestRateLimitedHeadBlocksLaterParts(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	s.ledger.db.Exec(`INSERT INTO outbox(id,channel,thread,text,next_try) VALUES('first','D123','100','part one',unixepoch()+60),('second','D123','100','part two',0),('other','D456','200','different channel',0)`)
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "other" {
		t.Fatalf("multipart FIFO bypassed rate-limited head: %s", d.ID)
	}
	if _, err = s.ledger.outgoing(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("later part sent before earlier retry")
	}
}
func TestThinMentionThenMessageRetainsAttachment(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("mention", "100", "", "hello")
	e.Kind = "mention"
	accept(t, s, e)
	e.EventID = "message"
	e.Kind = "message"
	e.Files = []Attachment{{ID: "F1"}}
	accept(t, s, e)
	q, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if q.Event.Kind != "mention" || len(q.Event.Files) != 1 {
		t.Fatalf("thin mention lost canonical-message file: %+v", q.Event)
	}
}

func TestMentionUpgradeSurvivesStaleIgnoreAndClaim(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("plain", "100", "", "hello")
	e.Channel = "C123"
	e.Direct = false
	accept(t, s, e)
	stale, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	e.Kind = "mention"
	e.EventID = "mention"
	accept(t, s, e)
	if err = s.ledger.ignore(ctx, stale); err != nil {
		t.Fatal(err)
	}
	current, err := s.ledger.next(ctx, false)
	if err != nil || current.Event.Kind != "mention" {
		t.Fatalf("lost upgraded mention: %+v %v", current, err)
	}
	if claimed, err := s.ledger.claim(ctx, stale, route{ID: "stale"}); err != nil || claimed {
		t.Fatalf("claimed obsolete snapshot: %t %v", claimed, err)
	}
	if claimed, err := s.ledger.claim(ctx, current, route{ID: "current"}); err != nil || !claimed {
		t.Fatalf("failed current snapshot claim: %t %v", claimed, err)
	}
}

func TestStopReceiptFencesAlreadyQueuedAndClaimedOutput(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	r, err := s.resolve(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, q, r)
	s.ledger.finish(ctx, q, "late final", true)
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stop := inbound{Kind: "stop", EventID: "slash/stop", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Text: "stop " + r.ID}
	accept(t, s, stop)
	if send, err := s.ledger.beginSend(ctx, d.ID); err != nil || send {
		t.Fatalf("cancelled queued response reached HTTP: %t %v", send, err)
	}
	if countState(t, s.ledger, "outbox", "cancelled") != 1 {
		t.Fatal("unsent final not durably cancelled at receipt")
	}
}
func TestArtifactReplacementCannotEscapeAtDispatch(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	r, _ := s.resolve(ctx, event("e1", "100", "", "one"))
	os.MkdirAll(s.cfg.ArtifactDir, 0700)
	path := filepath.Join(s.cfg.ArtifactDir, "output.txt")
	os.WriteFile(path, []byte("safe"), 0600)
	if err := s.SendFile(ctx, r.ID, path, "artifact"); err != nil {
		t.Fatal(err)
	}
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "private.txt")
	os.WriteFile(outside, []byte("never upload"), 0600)
	os.Remove(path)
	os.Symlink(outside, path)
	if _, err = s.upload(ctx, d); err == nil {
		t.Fatal("replaced artifact symlink escaped root at dispatch")
	}
}
func TestAmbiguousSlackFailureIsUnknown(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	s.client.Transport = roundTripper(func(*http.Request) (*http.Response, error) {
		return response(200, `{"ok":false,"error":"internal_error"}`), nil
	})
	_, err := s.api(context.Background(), "chat.postMessage", s.cfg.BotToken, map[string]string{"text": "hello"})
	var ae *apiError
	if !errors.As(err, &ae) || !ae.Unknown {
		t.Fatalf("ambiguous Slack failure not unknown: %v", err)
	}
}

func TestNoDraftEvenWhenStreamingConfigured(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	s.cfg.NativeStreaming = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for countState(t, s.ledger, "inbox", "done") != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	var drafts int
	s.ledger.db.QueryRow(`SELECT count(*) FROM outbox WHERE operation='stream_start'`).Scan(&drafts)
	if drafts != 0 || countState(t, s.ledger, "inbox", "done") != 1 {
		t.Fatal("draft created or final missing")
	}
}

func TestUnknownStreamFinalNeverFallsBack(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	ctx := context.Background()
	var calls int
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/api/chat.stopStream" {
			t.Error("ambiguous stream final fell back to another message")
		}
		return response(500, "failed"), nil
	})
	s.ledger.db.Exec(`INSERT INTO outbox(id,inbox_seq,part,channel,thread,text,operation,state,message_ts) VALUES('draft',1,-1,'C123','100','Working','stream_start','accepted','500')`)
	_, err := s.stream(ctx, delivery{ID: "final", InboxSeq: 1, Channel: "C123", Thread: "100", Text: "answer", Operation: "stream_final"})
	var ae *apiError
	if !errors.As(err, &ae) || !ae.Unknown || calls != 1 {
		t.Fatalf("unknown final policy broken: %v %d", err, calls)
	}
}
func TestRejectedStreamFallsBackOnce(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	ctx := context.Background()
	var methods []string
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		methods = append(methods, req.URL.Path)
		if req.URL.Path == "/api/chat.stopStream" {
			return response(200, `{"ok":false,"error":"stream_not_found"}`), nil
		}
		return response(200, `{"ok":true,"ts":"600"}`), nil
	})
	s.ledger.db.Exec(`INSERT INTO outbox(id,inbox_seq,part,channel,thread,text,operation,state,message_ts) VALUES('draft',1,-1,'C123','100','Working','stream_start','accepted','500')`)
	out, err := s.stream(ctx, delivery{ID: "final", InboxSeq: 1, Channel: "C123", Thread: "100", Text: "answer", Operation: "stream_final"})
	if err != nil {
		t.Fatal(err)
	}
	if string(out["ts"]) != `"600"` || len(methods) != 2 || methods[1] != "/api/chat.postMessage" {
		t.Fatalf("known rejected final fallback wrong: %v", methods)
	}
}
func TestCancellationQueuesNativeStreamAbort(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	q, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, q, r)
	if _, err := s.ledger.db.Exec(`INSERT INTO outbox(id,inbox_seq,part,channel,thread,text,operation,state,message_ts) VALUES(?,?,-1,'D123','100','Working','stream_start','pending','')`, newID(), q.Seq); err != nil {
		t.Fatal(err)
	}
	d, _ := s.ledger.outgoing(ctx)
	s.ledger.delivered(ctx, d.ID, "accepted", "500", "", 0)
	stop := inbound{Kind: "stop", EventID: "slash/stop-stream", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Text: "stop " + r.ID}
	accept(t, s, stop)
	abort, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if abort.Operation != "stream_abort" || abort.StreamTS != "500" {
		t.Fatalf("did not durably stop native draft: %+v", abort)
	}
}
func TestStatusRevisionCannotDowngradeNewRun(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	var statuses []string
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		var p struct {
			Status string `json:"status"`
		}
		json.NewDecoder(req.Body).Decode(&p)
		statuses = append(statuses, p.Status)
		return response(200, `{"ok":true}`), nil
	})
	e := event("e1", "100", "", "one")
	s.setStatus(context.Background(), e, StatusProcessing, 5)
	s.setStatus(context.Background(), e, StatusActive, 4)
	if len(statuses) != 1 || statuses[0] != "processing" {
		t.Fatalf("late active overwrote current processing: %v", statuses)
	}
}

func TestStopDoesNotReopenCompletedHistoricalStreams(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	q, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, q, r)
	if _, err := s.ledger.db.Exec(`INSERT INTO outbox(id,inbox_seq,part,channel,thread,text,operation,state,message_ts) VALUES(?,?,-1,'D123','100','Working','stream_start','pending','')`, newID(), q.Seq); err != nil {
		t.Fatal(err)
	}
	draft, _ := s.ledger.outgoing(ctx)
	s.ledger.delivered(ctx, draft.ID, "accepted", "500", "", 0)
	s.ledger.finish(ctx, q, "answer", true)
	final, _ := s.ledger.outgoing(ctx)
	s.ledger.delivered(ctx, final.ID, "accepted", "500", "", 0)
	stop := inbound{Kind: "stop", EventID: "slash/stop-completed", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Text: "stop " + r.ID}
	accept(t, s, stop)
	if _, err := s.ledger.outgoing(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("Stop reopened an already-completed historical stream")
	}
	if countState(t, s.ledger, "inbox", "done") != 1 {
		t.Fatal("Stop rewrote completed history")
	}
}

func TestLateAttachmentDuringRunBecomesOneFileOnlyAmendment(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("e1", "100", "", "perform original task")
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	original, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, original, r)
	late := e
	late.EventID = "e2"
	late.Kind = "mention"
	late.Files = []Attachment{{ID: "FLATE", Name: "late.txt"}}
	accept(t, s, late)
	if _, err := s.ledger.next(ctx, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("attachment update overtook running original")
	}
	if err := s.ledger.finish(ctx, original, "original answer", true); err != nil {
		t.Fatal(err)
	}
	amendment, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if amendment.Event.Kind != "attachment_update" || amendment.Event.SourceSeq != original.Seq || len(amendment.Event.Files) != 1 || strings.Contains(amendment.Event.Text, "perform original task") {
		t.Fatalf("not file-only amendment: %+v", amendment.Event)
	}
	late.EventID = "e3"
	accept(t, s, late)
	var count int
	s.ledger.db.QueryRow(`SELECT count(*) FROM inbox WHERE kind='attachment_update'`).Scan(&count)
	if count != 1 {
		t.Fatalf("late retry duplicated amendment: %d", count)
	}
}
func TestLateAttachmentAfterCompleteAndPendingMerge(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	late := e
	late.EventID = "e2"
	late.Files = []Attachment{{ID: "FPENDING"}}
	accept(t, s, late)
	q, _ := s.ledger.next(ctx, false)
	if len(q.Event.Files) != 1 {
		t.Fatal("pending late file not merged")
	}
	r, _ := s.resolve(ctx, q.Event)
	s.ledger.claim(ctx, q, r)
	s.ledger.finish(ctx, q, "answer", true)
	late.EventID = "e3"
	late.Files = append(late.Files, Attachment{ID: "FCOMPLETED"})
	accept(t, s, late)
	amendment, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(amendment.Event.Files) != 1 || amendment.Event.Files[0].ID != "FCOMPLETED" {
		t.Fatalf("amended old file twice: %+v", amendment.Event.Files)
	}
}
func TestFailedAndCancelledSourcesNeverReplayLateFiles(t *testing.T) {
	for _, state := range []string{"failed", "cancelled", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
			ctx := context.Background()
			e := event("e1", "100", "", "one")
			accept(t, s, e)
			r, _ := s.resolve(ctx, e)
			q, _ := s.ledger.next(ctx, false)
			s.ledger.claim(ctx, q, r)
			late := e
			late.EventID = "late"
			late.Files = []Attachment{{ID: "FLATE"}}
			accept(t, s, late)
			s.ledger.db.Exec(`UPDATE inbox SET state=? WHERE seq=?`, state, q.Seq)
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- s.foreground(ctx) }()
			eventually(t, func() bool { return countState(t, s.ledger, "inbox", "ignored") == 1 })
			cancel()
			<-done
			var hCalls int
			s.handler.(*testHandler).mu.Lock()
			hCalls = len(s.handler.(*testHandler).calls)
			s.handler.(*testHandler).mu.Unlock()
			if hCalls != 0 {
				t.Fatal("late file replayed failed/cancelled source")
			}
		})
	}
}
func TestFileSharedFindsExactRecordedOwnerSource(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	q, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, q, r)
	s.ledger.finish(ctx, q, "answer", true)
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		assertFilesInfoGET(t, req, "FLATE")
		return response(200, `{"ok":true,"file":{"id":"FLATE","user":"UOWNER","name":"late.txt","mimetype":"text/plain","shares":{"private":{"D123":[{"ts":"100"}],"DOTHER":[{"ts":"999"}]}}}}`), nil
	})
	shared := inbound{Kind: "file_shared", EventID: "file-share", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Files: []Attachment{{ID: "FLATE"}}}
	accept(t, s, shared)
	fileEvent, _ := s.ledger.next(ctx, false)
	if err := s.sharedFile(ctx, fileEvent); err != nil {
		t.Fatal(err)
	}
	amendment, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if amendment.Event.SourceSeq != q.Seq || amendment.Event.Kind != "attachment_update" || amendment.Event.Files[0].ID != "FLATE" {
		t.Fatalf("file shared routed to guessed source: %+v", amendment.Event)
	}
}
func TestUnmatchedFileSharedCannotCreateConversation(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	ctx := context.Background()
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		return response(200, `{"ok":true,"file":{"id":"FLATE","user":"UOWNER","shares":{"private":{"D123":[{"ts":"unknown"}]}}}}`), nil
	})
	shared := inbound{Kind: "file_shared", EventID: "unmatched", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Files: []Attachment{{ID: "FLATE"}}}
	accept(t, s, shared)
	q, _ := s.ledger.next(ctx, false)
	if err := s.sharedFile(ctx, q); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "inbox", "ignored") != 1 {
		t.Fatal("unmatched file event not visibly ignored")
	}
	var n int
	s.ledger.db.QueryRow(`SELECT count(*) FROM routes`).Scan(&n)
	if n != 0 {
		t.Fatal("file share created guessed conversation")
	}
}

type recoverableTestHandler struct {
	*testHandler
	results   map[string]string
	inputKeys []string
	lookedUp  []string
}

func (h *recoverableTestHandler) RespondInput(ctx context.Context, id, key, text string) (string, error) {
	h.mu.Lock()
	h.inputKeys = append(h.inputKeys, key)
	h.mu.Unlock()
	answer, err := h.Respond(ctx, id, text)
	if err == nil {
		h.mu.Lock()
		h.results[key] = answer
		h.mu.Unlock()
	}
	return answer, err
}
func (h *recoverableTestHandler) RespondInputWithAttachments(ctx context.Context, id, key, text string, attachments []Attachment) (string, error) {
	return h.RespondInput(ctx, id, key, text)
}
func (h *recoverableTestHandler) CompletedResponse(ctx context.Context, key string) (string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lookedUp = append(h.lookedUp, key)
	answer, ok := h.results[key]
	return answer, ok, nil
}
func TestRecoveredEngineFinalIsDeliveredWithoutModelReplay(t *testing.T) {
	base := &testHandler{}
	s := newTestService(t, base, apiFixture(t).URL+"/")
	h := &recoverableTestHandler{testHandler: base, results: make(map[string]string)}
	s.handler = h
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	q, _ := s.ledger.next(ctx, false)
	s.ledger.claim(ctx, q, r)
	key := s.ledger.inputID(q.Seq)
	answer, err := h.RespondInput(ctx, r.Conversation, key, e.Text)
	if err != nil {
		t.Fatal(err)
	}
	// Crash after the engine committed its final, before transport finish creates outbox intent.
	if err = s.ledger.close(); err != nil {
		t.Fatal(err)
	}
	s.ledger, err = openLedger(s.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if s.ledger.inputID(q.Seq) != key {
		t.Fatal("input identity changed across restart")
	}
	if err = s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	var text string
	s.ledger.db.QueryRow(`SELECT count(*),text FROM outbox`).Scan(&n, &text)
	if n != 1 || text != answer || len(base.calls) != 1 {
		t.Fatalf("recovery lost/duplicated answer or replayed engine: count=%d answer=%q calls=%v", n, text, base.calls)
	}
	if countState(t, s.ledger, "inbox", "done") != 1 {
		t.Fatal("recovered input did not complete transport state")
	}
}
func TestRecoveryNeverReplaysUnknownOrCancelledInput(t *testing.T) {
	base := &testHandler{}
	s := newTestService(t, base, apiFixture(t).URL+"/")
	h := &recoverableTestHandler{testHandler: base, results: make(map[string]string)}
	s.handler = h
	ctx := context.Background()
	for i, state := range []string{"interrupted", "cancelled"} {
		e := event(fmt.Sprint(i), fmt.Sprint(100+i), "", "one")
		accept(t, s, e)
		q, _ := s.ledger.next(ctx, false)
		s.ledger.db.Exec(`UPDATE inbox SET state=? WHERE seq=?`, state, q.Seq)
		if state == "cancelled" {
			h.results[s.ledger.inputID(q.Seq)] = "must not deliver"
		}
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.ledger.db.QueryRow(`SELECT count(*) FROM outbox`).Scan(&n)
	if n != 0 || len(base.calls) != 0 || len(h.lookedUp) != 1 {
		t.Fatalf("recovery replayed/checked cancelled input: outbox=%d calls=%v lookups=%v", n, base.calls, h.lookedUp)
	}
}
func TestForegroundUsesDurableInputCorrelation(t *testing.T) {
	base := &testHandler{}
	s := newTestService(t, base, apiFixture(t).URL+"/")
	h := &recoverableTestHandler{testHandler: base, results: make(map[string]string)}
	s.handler = h
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	accept(t, s, event("e1", "100", "", "one"))
	eventually(t, func() bool { return countState(t, s.ledger, "inbox", "done") == 1 })
	cancel()
	<-done
	if len(h.inputKeys) != 1 || h.inputKeys[0] != s.ledger.inputID(1) {
		t.Fatalf("engine did not receive stable input key: %v", h.inputKeys)
	}
}
