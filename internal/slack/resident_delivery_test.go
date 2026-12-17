package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/input"
)

type deliveryDecision struct {
	text            string
	post, completed bool
}

// deliveryHandler is a fake engine with one Resident conversation.
type deliveryHandler struct {
	*testHandler
	mu         sync.Mutex
	epoch      int64
	dm         bool
	respond    func(key string) (string, error)
	decisions  map[string]deliveryDecision
	legacy     []string
	receipts   map[string]string
	ingressErr error
	notices    map[string]bool
}

func newDeliveryHandler() *deliveryHandler {
	return &deliveryHandler{testHandler: &testHandler{}, epoch: 1, dm: true, decisions: map[string]deliveryDecision{}, receipts: map[string]string{}, notices: map[string]bool{}}
}
func (h *deliveryHandler) ResidentIngress(context.Context) (string, int64, bool, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return "resident", h.epoch, h.dm, true, h.ingressErr
}
func (h *deliveryHandler) ResidentFinalPost(_ context.Context, key string) (string, bool, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.decisions[key]
	return d.text, d.post, d.completed, nil
}
func (h *deliveryHandler) ResidentFailureNotice(_ context.Context, key string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.notices[key], nil
}
func (h *deliveryHandler) RespondInput(ctx context.Context, id, key, text string) (string, error) {
	h.testHandler.Respond(ctx, id, text)
	h.mu.Lock()
	fn := h.respond
	h.mu.Unlock()
	if fn == nil {
		return "", nil
	}
	return fn(key)
}
func (h *deliveryHandler) RespondInputWithAttachments(ctx context.Context, id, key, text string, _ []Attachment) (string, error) {
	return h.RespondInput(ctx, id, key, text)
}
func (h *deliveryHandler) CompletedResponse(_ context.Context, key string) (string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.legacy = append(h.legacy, key)
	return "legacy text", true, nil
}
func (h *deliveryHandler) InputReceipt(_ context.Context, key string) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if status, ok := h.receipts[key]; ok {
		return status, "", nil
	}
	return "unknown", "", nil
}
func (h *deliveryHandler) decide(key string, d deliveryDecision) {
	h.mu.Lock()
	h.decisions[key] = d
	h.mu.Unlock()
}

type deliveryCall struct {
	Method string
	Body   map[string]any
}

// deliveryAPI answers every Slack call with status code and records it.
func deliveryAPI(t *testing.T, code int) (*httptest.Server, func() []deliveryCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []deliveryCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := deliveryCall{Method: r.URL.Path[1:]}
		json.Unmarshal(raw, &c.Body)
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		w.WriteHeader(code)
		io.WriteString(w, `{"ok":true,"ts":"900.1"}`)
	}))
	t.Cleanup(server.Close)
	return server, func() []deliveryCall { mu.Lock(); defer mu.Unlock(); return append([]deliveryCall(nil), calls...) }
}

func deliveryService(t *testing.T, code int) (*Service, *deliveryHandler, func() []deliveryCall) {
	t.Helper()
	server, calls := deliveryAPI(t, code)
	h := newDeliveryHandler()
	s := newTestService(t, h.testHandler, server.URL+"/")
	s.handler = h
	return s, h, calls
}

func deliveryMention(id, ts string) inbound {
	return inbound{Kind: "mention", EventID: id, Workspace: "TOWNER", User: "UOWNER", Channel: "C900", TS: ts, Text: "hi"}
}

// deliveryForeground runs the foreground loop until every accepted input left pending.
func deliveryForeground(t *testing.T, s *Service, inputs int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	eventually(t, func() bool {
		var n int
		s.ledger.db.QueryRow(`SELECT count(*) FROM inbox WHERE state NOT IN ('pending','running')`).Scan(&n)
		return n == inputs
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func deliveryRun(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.deliver(ctx) }()
	eventually(t, func() bool {
		var n int
		s.ledger.db.QueryRow(`SELECT count(*) FROM outbox WHERE state IN ('pending','claimed','sending')`).Scan(&n)
		return n == 0
	})
	cancel()
	<-done
}

func deliveryRows(t *testing.T, s *Service) int {
	t.Helper()
	var n int
	if err := s.ledger.db.QueryRow(`SELECT count(*) FROM outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func deliveryState(t *testing.T, s *Service, seq int64) string {
	t.Helper()
	var state string
	if err := s.ledger.db.QueryRow(`SELECT state FROM inbox WHERE seq=?`, seq).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestResidentFinalFollowsDurableDecision(t *testing.T) {
	s, h, calls := deliveryService(t, 200)
	h.respond = func(key string) (string, error) {
		switch key {
		case s.ledger.inputID(1):
			h.decide(key, deliveryDecision{completed: true}) // auto with an empty final
		case s.ledger.inputID(2):
			h.decide(key, deliveryDecision{text: "prepared, not sent", completed: true}) // manual
		case s.ledger.inputID(3):
			h.decide(key, deliveryDecision{text: "durable answer", post: true, completed: true})
		case s.ledger.inputID(4):
			h.decide(key, deliveryDecision{post: true, completed: true}) // nothing to post, no placeholder
		}
		return "returned text is never posted", nil
	}
	for i, ts := range []string{"100", "101", "102", "103"} {
		accept(t, s, event(fmt.Sprint("e", i), ts, "", "hello"))
	}
	deliveryForeground(t, s, 4)
	for seq := int64(1); seq <= 4; seq++ {
		if state := deliveryState(t, s, seq); state != "done" {
			t.Fatalf("input %d state %s", seq, state)
		}
	}
	var text string
	if err := s.ledger.db.QueryRow(`SELECT text FROM outbox WHERE inbox_seq=3`).Scan(&text); err != nil || text != "durable answer" || deliveryRows(t, s) != 1 {
		t.Fatalf("posted %q rows=%d err=%v", text, deliveryRows(t, s), err)
	}
	for _, ts := range []string{"100", "101", "103"} {
		if seen, _ := s.ledger.seen(context.Background(), "TOWNER/D123/"+ts); seen != ts {
			t.Fatalf("silent input %s not marked seen: %q", ts, seen)
		}
	}
	for _, c := range calls() {
		if c.Method == "agents.sessions.setStatus" {
			t.Fatal("Resident turn set a native status")
		}
	}
	if len(h.legacy) != 0 {
		t.Fatalf("Resident input used text lookup: %v", h.legacy)
	}
}

func TestResidentFailuresPostOnlyTheOwedNotice(t *testing.T) {
	s, h, calls := deliveryService(t, 200)
	for seq := int64(1); seq <= 5; seq++ {
		h.notices[s.ledger.inputID(seq)] = seq != 1
	}
	h.respond = func(key string) (string, error) {
		switch key {
		case s.ledger.inputID(1):
			return "", errors.New("provider failed: secret detail") // manual, or no persisted auto decision
		case s.ledger.inputID(2):
			return "", fmt.Errorf("admission: %w", input.ErrResidentFenced)
		case s.ledger.inputID(4):
			return "", errors.New("provider failed: secret detail")
		case s.ledger.inputID(5):
			h.mu.Lock()
			h.epoch = 2 // turned Off and On while the run failed
			h.mu.Unlock()
			return "", errors.New("provider failed: secret detail")
		}
		return "completed without a decision", nil
	}
	for i, ts := range []string{"100", "101", "102", "103", "104"} {
		accept(t, s, event(fmt.Sprint("e", i), ts, "", "hello"))
	}
	deliveryForeground(t, s, 5)
	for seq, want := range map[int64]string{1: "failed", 2: "ignored", 3: "failed", 4: "failed", 5: "failed"} {
		if state := deliveryState(t, s, seq); state != want {
			t.Fatalf("input %d state %s, want %s", seq, state, want)
		}
	}
	var seq int64
	var thread, text string
	if err := s.ledger.db.QueryRow(`SELECT inbox_seq,thread,text FROM outbox`).Scan(&seq, &thread, &text); err != nil || seq != 4 || thread != "103" || text != residentFailureNotice || deliveryRows(t, s) != 1 {
		t.Fatalf("failure notice: seq=%d thread=%q text=%q rows=%d err=%v", seq, thread, text, deliveryRows(t, s), err)
	}
	for _, c := range calls() {
		if c.Method == "agents.sessions.setStatus" {
			t.Fatal("Resident turn set a native status")
		}
	}
	if seen, _ := s.ledger.seen(context.Background(), "TOWNER/D123/103"); seen != "" {
		t.Fatal("failed input marked seen")
	}
}

func TestResidentFailureNoticeRecoversOnce(t *testing.T) {
	s, h, _ := deliveryService(t, 200)
	ctx := context.Background()
	for i, ts := range []string{"100", "101", "102"} {
		accept(t, s, event(fmt.Sprint("e", i), ts, "", "hello"))
	}
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET state='interrupted',steer_root=seq,recover=1`); err != nil {
		t.Fatal(err)
	}
	// The engine committed each run as failed before the transport finished it.
	h.notices[s.ledger.inputID(1)] = true
	h.notices[s.ledger.inputID(3)] = true
	for seq := 1; seq <= 3; seq++ {
		h.receipts[s.ledger.inputID(int64(seq))] = "failed"
	}
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET resident_epoch=2 WHERE seq=3`); err != nil {
		t.Fatal(err)
	}
	for restart := 0; restart < 2; restart++ {
		if err := s.ledger.close(); err != nil {
			t.Fatal(err)
		}
		var err error
		if s.ledger, err = openLedger(s.cfg.DBPath); err != nil {
			t.Fatal(err)
		}
		if err = s.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var seq int64
	var text string
	if err := s.ledger.db.QueryRow(`SELECT inbox_seq,text FROM outbox`).Scan(&seq, &text); err != nil || seq != 1 || text != residentFailureNotice || deliveryRows(t, s) != 1 {
		t.Fatalf("recovered notice: seq=%d text=%q rows=%d err=%v", seq, text, deliveryRows(t, s), err)
	}
	for seq, want := range map[int64]string{1: "failed", 2: "interrupted", 3: "interrupted"} {
		if state := deliveryState(t, s, seq); state != want {
			t.Fatalf("input %d state %s, want %s", seq, state, want)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("recovery ran the model: %v", h.calls)
	}
}

func TestResidentRecoveryUsesDecisionAcrossRestarts(t *testing.T) {
	s, h, _ := deliveryService(t, 200)
	ctx := context.Background()
	for i, ts := range []string{"100", "101", "102", "103"} {
		accept(t, s, event(fmt.Sprint("e", i), ts, "", "hello"))
	}
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET state='interrupted',steer_root=seq,recover=1`); err != nil {
		t.Fatal(err)
	}
	h.decide(s.ledger.inputID(1), deliveryDecision{text: "manual final", completed: true})
	h.decide(s.ledger.inputID(2), deliveryDecision{text: "auto final", post: true, completed: true})
	h.decide(s.ledger.inputID(3), deliveryDecision{completed: true})
	h.receipts[s.ledger.inputID(4)] = "unknown"
	for restart := 0; restart < 2; restart++ {
		if err := s.ledger.close(); err != nil {
			t.Fatal(err)
		}
		var err error
		if s.ledger, err = openLedger(s.cfg.DBPath); err != nil {
			t.Fatal(err)
		}
		if err = s.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var text string
	if err := s.ledger.db.QueryRow(`SELECT text FROM outbox`).Scan(&text); err != nil || text != "auto final" || deliveryRows(t, s) != 1 {
		t.Fatalf("recovered posts rows=%d text=%q err=%v", deliveryRows(t, s), text, err)
	}
	for seq, want := range map[int64]string{1: "done", 2: "done", 3: "done", 4: "pending"} {
		if state := deliveryState(t, s, seq); state != want {
			t.Fatalf("input %d state %s, want %s", seq, state, want)
		}
	}
	if len(h.legacy) != 0 || len(h.calls) != 0 {
		t.Fatalf("recovery used text lookup or ran the model: legacy=%v calls=%v", h.legacy, h.calls)
	}
}

// deliveryInputs admits a top-level DM and a channel mention to the Resident as two audiences.
func deliveryInputs(t *testing.T, s *Service, h *deliveryHandler) (dm, mention ResidentTarget) {
	t.Helper()
	h.respond = func(key string) (string, error) {
		h.decide(key, deliveryDecision{completed: true})
		return "", nil
	}
	accept(t, s, event("e-dm", "100", "", "from the DM"))
	accept(t, s, deliveryMention("e-mention", "200"))
	deliveryForeground(t, s, 2)
	return ResidentTarget{InputKey: s.ledger.inputID(1), Conversation: "resident", Epoch: 1},
		ResidentTarget{InputKey: s.ledger.inputID(2), Conversation: "resident", Epoch: 1}
}

func TestResidentActionsTargetTheExactInput(t *testing.T) {
	s, h, calls := deliveryService(t, 200)
	ctx := context.Background()
	dm, mention := deliveryInputs(t, s, h)
	before := len(calls())
	queued := func(state string, err error) {
		t.Helper()
		if err != nil || state != "queued" {
			t.Fatalf("queue: %q %v", state, err)
		}
	}
	queued(s.ResidentReply(ctx, "reply/run-2/call-1", mention, "channel answer"))
	queued(s.ResidentReact(ctx, "react/run-2/call-2", mention, ":eyes:"))
	queued(s.ResidentReply(ctx, "reply/run-1/call-1", dm, "dm answer"))
	// A reaction queued as a character before names were normalized.
	queued(s.residentAction(ctx, "react/run-1/call-2", dm, "react", []string{"👍"}))
	deliveryRun(t, s)
	got := map[string]deliveryCall{}
	for _, c := range calls()[before:] {
		got[c.Method+":"+fmt.Sprint(c.Body["channel"])] = c
	}
	if c := got["chat.postMessage:C900"]; c.Body["thread_ts"] != "200" || c.Body["markdown_text"] != "channel answer" {
		t.Fatalf("channel reply: %+v", c)
	}
	if c := got["reactions.add:C900"]; c.Body["timestamp"] != "200" || c.Body["name"] != "eyes" {
		t.Fatalf("reaction: %+v", c)
	}
	if c := got["chat.postMessage:D123"]; c.Body["markdown_text"] != "dm answer" {
		t.Fatalf("DM reply: %+v", c)
	}
	if c := got["reactions.add:D123"]; c.Body["timestamp"] != "100" || c.Body["name"] != "+1" {
		t.Fatalf("legacy reaction: %+v", c)
	}
	if n := len(calls()) - before; n != 4 {
		t.Fatalf("Slack calls %d", n)
	}
	if state, err := s.ResidentReply(ctx, "reply/run-2/call-1", mention, "channel answer"); err != nil || state != "queued" {
		t.Fatalf("repeated action: %q %v", state, err)
	}
	if state, err := s.ResidentReply(ctx, "reply/run-2/call-1", mention, "other text"); state != "rejected" || !errors.Is(err, ErrResidentTarget) {
		t.Fatalf("reused action ID with other content: %v", err)
	}
	if _, err := s.ResidentReply(ctx, "reply/run-2/call-1", dm, "channel answer"); !errors.Is(err, ErrResidentTarget) {
		t.Fatalf("reused action ID for another audience: %v", err)
	}
	if n := deliveryRows(t, s); n != 4 {
		t.Fatalf("outbox rows %d", n)
	}
	// Resident actions carry text only: no outbox row uploads a file.
	var files int
	if err := s.ledger.db.QueryRow(`SELECT count(*) FROM outbox WHERE COALESCE(file_path,'')<>''`).Scan(&files); err != nil || files != 0 {
		t.Fatalf("outbox rows with a file: %d %v", files, err)
	}
}

func TestResidentActionsRefuseStaleTargets(t *testing.T) {
	s, h, _ := deliveryService(t, 200)
	ctx := context.Background()
	dm, mention := deliveryInputs(t, s, h)
	accept(t, s, event("e-pending", "300", "", "not yet run"))
	pending := ResidentTarget{InputKey: s.ledger.inputID(3), Conversation: "resident", Epoch: 1}
	otherLedger := mention
	otherLedger.InputKey = "slack:other-ledger:2"
	otherConversation := mention
	otherConversation.Conversation = "conversation-1"
	oldEpoch := mention
	oldEpoch.Epoch = 2
	rejected := func(name string) func(string, error) {
		return func(state string, err error) {
			t.Helper()
			if state != "rejected" || !errors.Is(err, ErrResidentTarget) {
				t.Fatalf("%s: %q %v", name, state, err)
			}
		}
	}
	rejected("other ledger")(s.ResidentReply(ctx, "a1", otherLedger, "x"))
	rejected("other conversation")(s.ResidentReply(ctx, "a2", otherConversation, "x"))
	rejected("other epoch")(s.ResidentReply(ctx, "a3", oldEpoch, "x"))
	rejected("not admitted")(s.ResidentReply(ctx, "a4", pending, "x"))
	rejected("empty text")(s.ResidentReply(ctx, "a5", mention, " "))
	rejected("empty emoji")(s.ResidentReact(ctx, "a5", mention, "::"))
	rejected("unknown emoji")(s.ResidentReact(ctx, "a5", mention, "☃ x"))
	h.mu.Lock()
	h.dm = false
	h.mu.Unlock()
	rejected("top-level DM after DM policy off")(s.ResidentReply(ctx, "a6", dm, "x"))
	if state, err := s.ResidentReply(ctx, "a7", mention, "x"); err != nil || state != "queued" {
		t.Fatalf("mention thread must keep working when DM policy is off: %q %v", state, err)
	}
	if _, err := s.ledger.db.Exec(`UPDATE aliases SET route_id='ordinary' WHERE key='TOWNER/C900/200'`); err != nil {
		t.Fatal(err)
	}
	rejected("rebound thread")(s.ResidentReply(ctx, "a8", mention, "x"))
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET body=json_set(body,'$.workspace','TOTHER') WHERE seq=2`); err != nil {
		t.Fatal(err)
	}
	rejected("other workspace")(s.ResidentReply(ctx, "a9", mention, "x"))
	h.mu.Lock()
	h.epoch = 2
	h.mu.Unlock()
	rejected("Resident turned off and on again")(s.ResidentReact(ctx, "a10", mention, "eyes"))
	if n := deliveryRows(t, s); n != 1 {
		t.Fatalf("refused actions queued rows: %d", n)
	}
}

func TestResidentActionStoreFailures(t *testing.T) {
	s, h, _ := deliveryService(t, 200)
	ctx := context.Background()
	_, mention := deliveryInputs(t, s, h)
	h.mu.Lock()
	h.ingressErr = errors.New("settings unreadable")
	h.mu.Unlock()
	if state, err := s.ResidentReply(ctx, "before-write", mention, "x"); state != "not_queued" || err == nil || errors.Is(err, ErrResidentTarget) {
		t.Fatalf("failure before any write: %q %v", state, err)
	}
	h.mu.Lock()
	h.ingressErr = nil
	h.mu.Unlock()
	// A deferred foreign key that cannot hold makes the outbox commit itself fail.
	for _, q := range []string{`PRAGMA foreign_keys=ON`, `CREATE TABLE commit_parent(id INTEGER PRIMARY KEY)`,
		`CREATE TABLE commit_child(parent INTEGER REFERENCES commit_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER commit_fails AFTER INSERT ON outbox BEGIN INSERT INTO commit_child(parent) VALUES(1); END`} {
		if _, err := s.ledger.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if state, err := s.ResidentReply(ctx, "commit", mention, "x"); state != "unknown" || err == nil {
		t.Fatalf("failed commit: %q %v", state, err)
	}
	if n := deliveryRows(t, s); n != 0 {
		t.Fatalf("rows after failed commit: %d", n)
	}
}

func TestResidentUnknownActionIsNeverRetried(t *testing.T) {
	s, h, calls := deliveryService(t, 503)
	ctx := context.Background()
	_, mention := deliveryInputs(t, s, h)
	before := len(calls())
	if _, err := s.ResidentReply(ctx, "reply/run/call", mention, "answer"); err != nil {
		t.Fatal(err)
	}
	deliveryRun(t, s)
	if err := s.ledger.close(); err != nil {
		t.Fatal(err)
	}
	var err error
	if s.ledger, err = openLedger(s.cfg.DBPath); err != nil {
		t.Fatal(err)
	}
	if state, err := s.ResidentReply(ctx, "reply/run/call", mention, "answer"); err != nil || state != "unknown" {
		t.Fatalf("repeat after unknown: %q %v", state, err)
	}
	deliveryRun(t, s)
	if n := len(calls()) - before; n != 1 || deliveryRows(t, s) != 1 {
		t.Fatalf("unknown send retried: calls=%d rows=%d", n, deliveryRows(t, s))
	}
}

func TestResidentReplyToOneShotInDMWhilePolicyOff(t *testing.T) {
	s, h, _ := deliveryService(t, 200)
	ctx := context.Background()
	h.dm = false
	h.respond = func(key string) (string, error) {
		h.decide(key, deliveryDecision{completed: true})
		return "", nil
	}
	_, d := residentControl(t, s, "t1", "D123", residentRequest, 1)
	if err := s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	deliveryForeground(t, s, 2)
	var seq int64
	if err := s.ledger.db.QueryRow(`SELECT seq FROM inbox WHERE kind='message' AND state='done'`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	target := ResidentTarget{InputKey: s.ledger.inputID(seq), Conversation: "resident", Epoch: 1}
	if state, err := s.ResidentReply(ctx, "reply/one-shot", target, "result"); err != nil || state != "queued" {
		t.Fatalf("one-shot reply: %q %v", state, err)
	}
	var channel, thread string
	if err := s.ledger.db.QueryRow(`SELECT channel,thread FROM outbox WHERE dedup_key='resident/reply/one-shot/0'`).Scan(&channel, &thread); err != nil || channel != "D123" || thread != "200" {
		t.Fatalf("one-shot reply target %s/%s %v", channel, thread, err)
	}
}
