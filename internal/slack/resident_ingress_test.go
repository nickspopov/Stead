package slack

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nickspopov/stead/internal/input"
)

type ingressHandler struct {
	*testHandler
	mu           sync.Mutex
	id           string
	epoch        int64
	dm, mentions bool
	epochs       map[string]int64 // input text -> resident epoch carried in ctx
}

func (h *ingressHandler) ResidentIngress(context.Context) (string, int64, bool, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.id, h.epoch, h.dm, h.mentions, nil
}

func (h *ingressHandler) set(epoch int64, dm, mentions bool) {
	h.mu.Lock()
	h.epoch, h.dm, h.mentions = epoch, dm, mentions
	h.mu.Unlock()
}

func (h *ingressHandler) Respond(ctx context.Context, id, text string) (string, error) {
	h.mu.Lock()
	h.epochs[text[strings.LastIndex(text, "\n")+1:]] = input.ResidentEpoch(ctx)
	h.mu.Unlock()
	return h.testHandler.Respond(ctx, id, text)
}

// routed returns the conversation each input text reached.
func (h *ingressHandler) routed() map[string]string {
	h.testHandler.mu.Lock()
	defer h.testHandler.mu.Unlock()
	out := map[string]string{}
	for _, call := range h.calls {
		id, text, _ := strings.Cut(call, ":")
		out[text[strings.LastIndex(text, "\n")+1:]] = id
	}
	return out
}

func newIngressService(t *testing.T) (*Service, *ingressHandler, *atomic.Int64) {
	t.Helper()
	var statuses atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "agents.sessions.setStatus") {
			statuses.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true,"ts":"900.1"}`)
	}))
	t.Cleanup(api.Close)
	h := &ingressHandler{testHandler: &testHandler{}, id: "resident", epochs: map[string]int64{}}
	s := newTestService(t, &testHandler{}, api.URL+"/")
	s.handler = h
	return s, h, &statuses
}

// drain runs the foreground until no input is pending or running.
func drain(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	eventually(t, func() bool {
		var n int
		s.ledger.db.QueryRow(`SELECT count(*) FROM inbox WHERE state IN ('pending','running')`).Scan(&n)
		return n == 0
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func dm(id, ts, thread, text string) inbound { return event(id, ts, thread, text) }

func mentionIn(id, channel, ts, thread, text string) inbound {
	e := event(id, ts, thread, text)
	e.Kind, e.Channel, e.Direct = "mention", channel, false
	return e
}

func inboxRow(t *testing.T, s *Service, ts string) (state string, epoch int64) {
	t.Helper()
	if err := s.ledger.db.QueryRow(`SELECT state,resident_epoch FROM inbox WHERE body LIKE '%"ts":"'||?||'"%'`, ts).Scan(&state, &epoch); err != nil {
		t.Fatal(err)
	}
	return state, epoch
}

func TestResidentDMOverlayKeepsOrdinaryRootAndThreads(t *testing.T) {
	s, h, statuses := newIngressService(t)
	accept(t, s, dm("e1", "100.1", "", "ordinary-root"))
	drain(t, s)
	ordinary := h.routed()["ordinary-root"]
	if ordinary == "" || ordinary == "resident" {
		t.Fatalf("ordinary root not created: %v", h.routed())
	}
	before := statuses.Load()

	h.set(1, true, false)
	accept(t, s, dm("e2", "101.1", "", "resident-top"))
	accept(t, s, dm("e3", "102.1", "100.1", "old-ordinary-thread"))
	accept(t, s, dm("e4", "103.1", "101.1", "resident-thread"))
	drain(t, s)
	got := h.routed()
	if got["resident-top"] != "resident" || got["resident-thread"] != "resident" || got["old-ordinary-thread"] != ordinary {
		t.Fatalf("overlay routing: %v", got)
	}
	if h.epochs["resident-top"] != 1 || h.epochs["old-ordinary-thread"] != 0 {
		t.Fatalf("epoch stamps: %v", h.epochs)
	}
	root, err := s.ledger.byAlias(context.Background(), "TOWNER/D123/")
	if err != nil || root.Conversation != ordinary {
		t.Fatalf("ordinary DM root alias changed: %+v %v", root, err)
	}
	var unsafe int
	s.ledger.db.QueryRow(`SELECT count(*) FROM routes WHERE resident_epoch>0 AND (reply_only=0 OR conversation!='resident' OR resident_epoch!=1)`).Scan(&unsafe)
	if unsafe != 0 {
		t.Fatal("a Resident route is not reply-only and epoch-stamped")
	}
	// Ordinary input ran once with status; Resident input set no Slack status.
	if after := statuses.Load(); after != before+2 {
		t.Fatalf("status calls for Resident input: before=%d after=%d", before, after)
	}

	h.set(1, false, false)
	accept(t, s, dm("e5", "104.1", "", "dm-policy-off"))
	accept(t, s, dm("e6", "105.1", "101.1", "resident-thread-still"))
	drain(t, s)
	got = h.routed()
	if got["dm-policy-off"] != ordinary || got["resident-thread-still"] != "resident" {
		t.Fatalf("policy off: %v", got)
	}
}

func TestResidentAdmissionIsStoredAtReceipt(t *testing.T) {
	s, h, statuses := newIngressService(t)
	accept(t, s, dm("e0", "99.1", "", "seed"))
	drain(t, s)
	before := statuses.Load()
	h.set(1, true, false)
	accept(t, s, dm("e1", "100.1", "", "for-resident"))
	h.set(0, false, false) // Off
	accept(t, s, dm("e2", "101.1", "", "while-off"))
	h.set(2, true, false) // On again, new epoch
	drain(t, s)
	got := h.routed()
	if _, ran := got["for-resident"]; ran {
		t.Fatalf("Resident input of an ended epoch ran: %v", got)
	}
	if got["while-off"] != got["seed"] {
		t.Fatalf("ordinary input switched audience after On: %v", got)
	}
	if state, epoch := inboxRow(t, s, "100.1"); state != "ignored" || epoch != 1 {
		t.Fatalf("fenced row: %s %d", state, epoch)
	}
	var posts int
	s.ledger.db.QueryRow(`SELECT count(*) FROM outbox o JOIN inbox i ON i.seq=o.inbox_seq WHERE i.resident_epoch>0`).Scan(&posts)
	if posts != 0 {
		t.Fatal("fenced Resident input queued a Slack post")
	}
	if statuses.Load() != before+2 { // processing and active for the ordinary input only
		t.Fatal("fenced Resident input set a Slack status")
	}
}

func TestUnmarkedPendingInputStaysOrdinary(t *testing.T) {
	s, h, _ := newIngressService(t)
	h.set(0, false, false)
	accept(t, s, dm("e1", "100.1", "", "queued-before"))
	h.set(1, true, true)
	drain(t, s)
	if got := h.routed()["queued-before"]; got == "" || got == "resident" {
		t.Fatalf("unmarked input reached %q", got)
	}
}

func TestResidentMentionPolicyAndPeers(t *testing.T) {
	s, h, _ := newIngressService(t)
	s.cfg.PeerUserIDs = []string{"UPEER"}
	accept(t, s, mentionIn("e1", "C1", "100.1", "", "ordinary-mention"))
	drain(t, s)
	ordinary := h.routed()["ordinary-mention"]
	h.set(1, true, true)
	accept(t, s, mentionIn("e2", "C1", "101.1", "100.1", "mention-in-ordinary-thread"))
	accept(t, s, mentionIn("e3", "C1", "102.1", "", "new-mention"))
	peer := dm("e4", "103.1", "", "peer-dm")
	peer.User = "UPEER"
	accept(t, s, peer)
	peerMention := mentionIn("e5", "C1", "104.1", "", "peer-mention")
	peerMention.User = "UPEER"
	accept(t, s, peerMention)
	drain(t, s)
	got := h.routed()
	if got["mention-in-ordinary-thread"] != ordinary || got["new-mention"] != "resident" {
		t.Fatalf("mention routing: %v", got)
	}
	if got["peer-dm"] == "resident" || got["peer-mention"] == "resident" {
		t.Fatalf("peer routed to the Resident by policy: %v", got)
	}
}

func TestStaleResidentAliasIsInactiveAndRemovedLazily(t *testing.T) {
	s, h, _ := newIngressService(t)
	accept(t, s, dm("e0", "99.1", "", "seed"))
	drain(t, s)
	ordinary := h.routed()["seed"]
	h.set(1, true, false)
	accept(t, s, dm("e1", "100.1", "", "resident-top"))
	drain(t, s)
	h.set(2, false, false) // later On epoch, DM policy cleared
	accept(t, s, dm("e2", "101.1", "100.1", "old-resident-thread"))
	drain(t, s)
	if got := h.routed()["old-resident-thread"]; got != ordinary {
		t.Fatalf("stale Resident thread routed to %q", got)
	}
	var stale int
	s.ledger.db.QueryRow(`SELECT count(*) FROM aliases a JOIN routes r ON r.id=a.route_id WHERE r.resident_epoch=1`).Scan(&stale)
	if stale != 0 {
		t.Fatal("stale Resident alias kept after use")
	}
}

func TestOrdinarySteeringNeverAbsorbsResidentInput(t *testing.T) {
	s, h, _ := newIngressService(t)
	ctx := context.Background()
	accept(t, s, dm("e1", "100.1", "", "ordinary-root"))
	q, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.resolve(ctx, q.Event)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ledger.claim(ctx, q, r); !ok || err != nil {
		t.Fatal(ok, err)
	}
	h.set(1, true, false)
	accept(t, s, dm("e2", "101.1", "", "resident-top"))
	// A later epoch drops the pending row's thread alias; the row must still not fall
	// through to the ordinary DM root.
	h.set(2, false, false)
	accept(t, s, dm("e3", "102.1", "101.1", "reply-after-on"))
	pulled, err := s.ledger.claimSteering(ctx, q, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pulled {
		if p.Event.TS == "101.1" {
			t.Fatal("ordinary run absorbed Resident input")
		}
	}
	if state, _ := inboxRow(t, s, "101.1"); state != "pending" {
		t.Fatalf("Resident input state %s", state)
	}
}

func TestResidentAttachmentAmendmentKeepsAdmission(t *testing.T) {
	s, h, _ := newIngressService(t)
	h.set(1, true, false)
	accept(t, s, dm("e1", "100.1", "", "resident-top"))
	drain(t, s)
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET state='done'`); err != nil {
		t.Fatal(err)
	}
	late := dm("e2", "100.1", "", "resident-top")
	late.Files = []Attachment{{ID: "F1", Name: "a.txt"}}
	h.set(0, false, false)
	accept(t, s, late)
	var epoch int64
	var routeID string
	if err := s.ledger.db.QueryRow(`SELECT resident_epoch,route_id FROM inbox WHERE kind='attachment_update'`).Scan(&epoch, &routeID); err != nil {
		t.Fatal(err)
	}
	if epoch != 1 || routeID == "" {
		t.Fatalf("amendment lost admission: %d %q", epoch, routeID)
	}
	drain(t, s)
	var state string
	s.ledger.db.QueryRow(`SELECT state FROM inbox WHERE kind='attachment_update'`).Scan(&state)
	if state != "ignored" || len(h.routed()) != 1 {
		t.Fatalf("amendment after Off: %s %v", state, h.routed())
	}
}

func TestResidentReplayGuardAndControls(t *testing.T) {
	s, h, _ := newIngressService(t)
	ctx := context.Background()
	h.set(1, true, false)
	accept(t, s, dm("e1", "100.1", "", "resident-top"))
	q, err := s.ledger.next(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ledger.db.Exec(`UPDATE inbox SET state='interrupted',recover=1 WHERE seq=?`, q.Seq); err != nil {
		t.Fatal(err)
	}
	h.set(2, true, false)
	s.handler = &receiptIngressHandler{h}
	if err = s.replayUnstarted(ctx, q, true); err != nil {
		t.Fatal(err)
	}
	if state, _ := inboxRow(t, s, "100.1"); state != "ignored" {
		t.Fatalf("stale Resident input replayed: %s", state)
	}

	cancels := h.testHandler.cancels
	stop := inbound{Kind: "stop", EventID: "stop-1", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Thread: "100.1"}
	text, err := s.control(ctx, &queued{Event: stop})
	if err != nil || text != staleResidentText || h.testHandler.cancels != cancels {
		t.Fatalf("stop by stale Resident thread: %q %v", text, err)
	}
	model := inbound{Kind: "command", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Thread: "100.1", Direct: true}
	s.handler = &modelIngressHandler{h}
	if text, err = s.modelControl(ctx, model, []string{"anthropic/x"}); err != nil || !strings.Contains(text, "Resident settings") {
		t.Fatalf("model control on a Resident thread: %q %v", text, err)
	}
}

type receiptIngressHandler struct{ *ingressHandler }

func (receiptIngressHandler) InputReceipt(context.Context, string) (string, string, error) {
	return "unknown", "", nil
}

type modelIngressHandler struct{ *ingressHandler }

func (modelIngressHandler) ConversationModel(context.Context, string) (string, string, string, error) {
	return "", "", "", errors.New("unexpected")
}
func (modelIngressHandler) SetConversationModel(context.Context, string, string, string, string) error {
	return errors.New("unexpected")
}

func TestBindPostedRouteStampsResidentEpoch(t *testing.T) {
	s, h, _ := newIngressService(t)
	ctx := context.Background()
	if err := s.BindPostedRoute(ctx, "resident", "C1", "", "200.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ledger.byAlias(ctx, "TOWNER/C1/200.1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Off Resident post bound a route: %v", err)
	}
	h.set(1, false, false)
	if err := s.BindPostedRoute(ctx, "resident", "C1", "", "201.1"); err != nil {
		t.Fatal(err)
	}
	r, err := s.ledger.byAlias(ctx, "TOWNER/C1/201.1")
	if err != nil || r.ResidentEpoch != 1 || !r.ReplyOnly {
		t.Fatalf("Resident post route: %+v %v", r, err)
	}
	h.set(2, false, false)
	if err = s.BindPostedRoute(ctx, "conversation-x", "C1", "201.1", "202.1"); err != nil {
		t.Fatal(err)
	}
	if r, err = s.ledger.byAlias(ctx, "TOWNER/C1/201.1"); err != nil || r.Conversation != "conversation-x" || r.ResidentEpoch != 0 {
		t.Fatalf("stale Resident alias blocked a new binding: %+v %v", r, err)
	}
}

func channelMessage(id, ts, thread, text string) inbound {
	e := event(id, ts, thread, text)
	e.Channel, e.Direct = "C1", false
	return e
}

// Slack delivers a channel message and its app_mention twin for the same ts in either
// order; both orderings must reach the audience the mention selects.
func TestResidentMentionTwinInEitherOrder(t *testing.T) {
	for _, mentionFirst := range []bool{false, true} {
		s, h, _ := newIngressService(t)
		h.set(1, false, true)
		msg, mention := channelMessage("e1", "100.1", "", "hello"), mentionIn("e2", "C1", "100.1", "", "hello")
		if mentionFirst {
			msg, mention = mention, msg
		}
		accept(t, s, msg)
		accept(t, s, mention)
		drain(t, s)
		if got := h.routed()["hello"]; got != "resident" || h.epochs["hello"] != 1 {
			t.Fatalf("mentionFirst=%t: routed to %q epoch %d", mentionFirst, got, h.epochs["hello"])
		}
		var rows int
		s.ledger.db.QueryRow(`SELECT count(*) FROM inbox`).Scan(&rows)
		if rows != 1 {
			t.Fatalf("mentionFirst=%t: %d inbox rows", mentionFirst, rows)
		}
	}
}

func TestMentionTwinNeverRetargetsAdmittedInput(t *testing.T) {
	s, h, _ := newIngressService(t)
	// A Resident thread of epoch 1 and an ordinary thread.
	h.set(1, false, true)
	accept(t, s, mentionIn("e1", "C1", "100.1", "", "resident-root"))
	drain(t, s)
	h.set(0, false, false)
	accept(t, s, mentionIn("e2", "C1", "200.1", "", "ordinary-root"))
	drain(t, s)
	ordinary := h.routed()["ordinary-root"]
	if h.routed()["resident-root"] != "resident" || ordinary == "" || ordinary == "resident" {
		t.Fatalf("setup: %v", h.routed())
	}
	h.set(1, false, true)
	accept(t, s, channelMessage("e3", "101.1", "100.1", "in-resident-thread"))
	accept(t, s, channelMessage("e4", "201.1", "200.1", "in-ordinary-thread"))
	h.set(2, false, true) // Off and On again before the twins arrive
	accept(t, s, mentionIn("e5", "C1", "101.1", "100.1", "in-resident-thread"))
	accept(t, s, mentionIn("e6", "C1", "201.1", "200.1", "in-ordinary-thread"))
	drain(t, s)
	got := h.routed()
	if _, ran := got["in-resident-thread"]; ran {
		t.Fatalf("input admitted for epoch 1 ran after Off/On: %v", got)
	}
	if state, epoch := inboxRow(t, s, "101.1"); state != "ignored" || epoch != 1 {
		t.Fatalf("epoch 1 input retargeted: %s %d", state, epoch)
	}
	if got["in-ordinary-thread"] != ordinary {
		t.Fatalf("ordinary thread input retargeted: %v", got)
	}
}

// A fenced mention must stay fenced: its plain message twin arriving after Off/On
// neither revives it nor re-decides its audience.
func TestFencedMentionIsNeverRevivedByItsTwin(t *testing.T) {
	s, h, _ := newIngressService(t)
	h.set(1, false, true)
	ev, err := s.normalize([]byte(`{"payload":{"team_id":"TOWNER","event_id":"mention","event":{"type":"app_mention","channel":"C1","ts":"110.1","user":"UOWNER","text":"<@APP> old"}}}`))
	if err != nil || ev == nil {
		t.Fatal(err)
	}
	accept(t, s, *ev)
	h.set(0, false, false)
	drain(t, s)
	if state, epoch := inboxRow(t, s, "110.1"); state != "ignored" || epoch != 1 {
		t.Fatalf("fence: %s %d", state, epoch)
	}
	for _, epoch := range []int64{0, 2} {
		h.set(epoch, false, true)
		twin, err := s.normalize([]byte(`{"payload":{"team_id":"TOWNER","event_id":"twin-` + string(rune('0'+epoch)) + `","event":{"type":"message","channel":"C1","ts":"110.1","user":"UOWNER","text":"old"}}}`))
		if err != nil || twin == nil {
			t.Fatal(err)
		}
		accept(t, s, *twin)
		again := *ev
		again.EventID = "mention-again-" + string(rune('0'+epoch))
		accept(t, s, again)
		drain(t, s)
		if len(h.routed()) != 0 {
			t.Fatalf("epoch %d: fenced row revived: %v", epoch, h.routed())
		}
		if state, stamped := inboxRow(t, s, "110.1"); state != "ignored" || stamped != 1 {
			t.Fatalf("epoch %d: fenced row changed: %s %d", epoch, state, stamped)
		}
	}
}

// An ignored, unaddressed plain message is still upgraded by its real mention.
func TestIgnoredPlainMessageUpgradedByMention(t *testing.T) {
	s, h, _ := newIngressService(t)
	accept(t, s, channelMessage("e1", "100.1", "", "late-mention"))
	drain(t, s)
	if state, _ := inboxRow(t, s, "100.1"); state != "ignored" {
		t.Fatalf("plain channel message: %s", state)
	}
	h.set(1, false, true)
	accept(t, s, mentionIn("e2", "C1", "100.1", "", "late-mention"))
	drain(t, s)
	if got := h.routed()["late-mention"]; got != "resident" {
		t.Fatalf("upgraded mention routed to %q", got)
	}
}

func TestRunInputLookupsUseIndexes(t *testing.T) {
	s, _, _ := newIngressService(t)
	for query, want := range map[string]string{
		runInputsSQL: "inbox_steer_root",
		`SELECT i.body FROM outbox o JOIN inbox i ON i.steer_root=o.inbox_seq WHERE o.id=?1 AND i.state='done'`: "inbox_steer_root",
	} {
		rows, err := s.ledger.db.Query(`EXPLAIN QUERY PLAN `+query, 1)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		joined := strings.Join(plan, "; ")
		if !strings.Contains(joined, want) || strings.Contains(joined, "SCAN i") || strings.Contains(joined, "SCAN inbox") || strings.Contains(joined, "inbox_dispatch") {
			t.Fatalf("plan for %q: %s", query, joined)
		}
	}
}
