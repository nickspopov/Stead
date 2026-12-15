package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

type residentTestHandler struct {
	testHandler
	stateMu sync.Mutex
	id      string
	epoch   int64
}

func (h *residentTestHandler) ResidentIngress(context.Context) (string, int64, bool, bool, error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	return h.id, h.epoch, false, false, nil
}

// ResidentFinalPost records an engine decision to post the run's answer.
func (h *residentTestHandler) ResidentFinalPost(context.Context, string) (string, bool, bool, error) {
	return "Resident answer", true, true, nil
}

func (h *residentTestHandler) set(id string, epoch int64) {
	h.stateMu.Lock()
	h.id, h.epoch = id, epoch
	h.stateMu.Unlock()
}

func newResidentService(t *testing.T, h Handler) *Service {
	t.Helper()
	s, err := New(Config{BotToken: "test-bot-secret", AppToken: "test-app-secret", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: t.TempDir() + "/slack.sqlite", APIURL: "http://127.0.0.1:1/"}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

const residentRequest = "resident message  please   apply\n\n  the saved\tconfig  "
const residentRequestBody = "please   apply\n\n  the saved\tconfig  "

// residentControl accepts one slash command stamped with epoch, runs the
// control and queues its reply, and returns the reply with its outbox row.
func residentControl(t *testing.T, s *Service, trigger, channel, text string, epoch int64) (string, delivery) {
	t.Helper()
	ctx := context.Background()
	accept(t, s, inbound{Kind: "command", EventID: "slash/" + trigger, Workspace: "TOWNER", User: "UOWNER", Channel: channel, Direct: strings.HasPrefix(channel, "D"), Text: text})
	if _, err := s.ledger.db.Exec(`UPDATE inbox SET resident_epoch=? WHERE physical=?`, epoch, "TOWNER/slash/"+trigger); err != nil {
		t.Fatal(err)
	}
	q, err := s.ledger.next(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := s.control(ctx, &q)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ledger.finish(ctx, q, reply, false); err != nil {
		t.Fatal(err)
	}
	d, err := s.ledger.outgoing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return reply, d
}

func oneshotRows(t *testing.T, s *Service) (routes, derived int) {
	t.Helper()
	if err := s.ledger.db.QueryRow(`SELECT (SELECT count(*) FROM routes WHERE resident_epoch>0),(SELECT count(*) FROM inbox WHERE kind!='command')`).Scan(&routes, &derived); err != nil {
		t.Fatal(err)
	}
	return routes, derived
}

func TestResidentMessageRefusesPrivatelyWithoutWake(t *testing.T) {
	cases := []struct {
		name, channel, text string
		handler             Handler
		stamped             int64
		want                string
	}{
		{"no resident handler", "D123", residentRequest, &testHandler{}, 1, "No Resident in this profile."},
		{"no resident", "D123", residentRequest, &residentTestHandler{}, 1, "No Resident in this profile."},
		{"off", "D123", residentRequest, &residentTestHandler{id: "resident-1"}, 0, "The Resident is off; nothing was sent or queued."},
		{"unstamped while on", "D123", residentRequest, &residentTestHandler{id: "resident-1", epoch: 2}, 0, "The Resident is off; nothing was sent or queued."},
		{"stamped by an earlier epoch", "D123", residentRequest, &residentTestHandler{id: "resident-1", epoch: 2}, 1, "The Resident is off; nothing was sent or queued."},
		{"channel", "C123", residentRequest, &residentTestHandler{id: "resident-1", epoch: 1}, 1, "Use /stead resident message in your DM with the app; nothing was sent."},
		{"empty body", "D123", "resident message   ", &residentTestHandler{id: "resident-1", epoch: 1}, 1, "Usage: /stead resident message TEXT, in your DM with the app."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newResidentService(t, tc.handler)
			reply, d := residentControl(t, s, "t1", tc.channel, tc.text, tc.stamped)
			if reply != tc.want {
				t.Fatalf("reply %q", reply)
			}
			if d.User != "UOWNER" || strings.Contains(d.Text, "apply") {
				t.Fatalf("refusal must be an ephemeral reply without the request: %+v", d)
			}
			if err := s.ledger.delivered(context.Background(), d.ID, "accepted", "200", "", 0); err != nil {
				t.Fatal(err)
			}
			if routes, derived := oneshotRows(t, s); routes != 0 || derived != 0 {
				t.Fatalf("refusal wrote routes=%d inbox=%d", routes, derived)
			}
			var aliases int
			s.ledger.db.QueryRow(`SELECT count(*) FROM aliases`).Scan(&aliases)
			if aliases != 0 {
				t.Fatalf("refusal bound %d aliases", aliases)
			}
		})
	}
}

func TestResidentMessageBindsAcceptedAnchorOnly(t *testing.T) {
	ctx := context.Background()
	h := &residentTestHandler{id: "resident-1", epoch: 3}
	s := newResidentService(t, h)
	ordinary, err := s.resolve(ctx, event("e1", "100", "", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	reply, d := residentControl(t, s, "t1", "D123", residentRequest, 3)
	if reply != residentAnchorText || d.Text != residentAnchorText {
		t.Fatalf("anchor %q / %q", reply, d.Text)
	}
	if d.User != "" || d.Thread != "" || d.Channel != "D123" {
		t.Fatalf("anchor must be a visible root post in the DM: %+v", d)
	}
	if routes, derived := oneshotRows(t, s); routes != 0 || derived != 0 {
		t.Fatal("request queued before the anchor was accepted")
	}
	if err = s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	var conv, channel, thread string
	var replyOnly bool
	var epoch int64
	if err = s.ledger.db.QueryRow(`SELECT r.conversation,r.channel,r.thread,r.reply_only,r.resident_epoch FROM aliases a JOIN routes r ON r.id=a.route_id WHERE a.key='TOWNER/D123/200'`).Scan(&conv, &channel, &thread, &replyOnly, &epoch); err != nil {
		t.Fatal(err)
	}
	if conv != "resident-1" || channel != "D123" || thread != "200" || !replyOnly || epoch != 3 {
		t.Fatalf("anchor route %s %s %s reply_only=%t epoch=%d", conv, channel, thread, replyOnly, epoch)
	}
	var physical, body, kind, routeID, rowThread, state string
	var rowEpoch int64
	if err = s.ledger.db.QueryRow(`SELECT physical,body,kind,route_id,thread,state,resident_epoch FROM inbox WHERE kind!='command'`).Scan(&physical, &body, &kind, &routeID, &rowThread, &state, &rowEpoch); err != nil {
		t.Fatal(err)
	}
	var request inbound
	if err = json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	r, _ := s.ledger.byAlias(ctx, "TOWNER/D123/200")
	if kind != "message" || state != "pending" || routeID != r.ID || rowEpoch != 3 || rowThread != "200" || !strings.HasPrefix(physical, "TOWNER/resident/") {
		t.Fatalf("derived row %s %s %s %s %s %d", physical, kind, state, routeID, rowThread, rowEpoch)
	}
	if request.Text != residentRequestBody || strings.HasPrefix(request.EventID, "slash/") || request.User != "UOWNER" || request.Thread != "200" || !request.Direct {
		t.Fatalf("derived request %+v", request)
	}
	root, err := s.ledger.byAlias(ctx, "TOWNER/D123/")
	if err != nil || root.ID != ordinary.ID {
		t.Fatal("one-shot moved the DM root alias")
	}
	if after, err := s.resolve(ctx, event("e2", "300", "", "plain DM")); err != nil || after.ID != ordinary.ID {
		t.Fatal("ordinary DM after the one-shot left its route")
	}
	var unanchored int
	s.ledger.db.QueryRow(`SELECT count(*) FROM routes WHERE resident_epoch=0 AND conversation='resident-1'`).Scan(&unanchored)
	if unanchored != 0 {
		t.Fatal("one-shot also bound an ordinary route")
	}
}

func TestResidentMessageDuplicateDeliveryQueuesOnce(t *testing.T) {
	ctx := context.Background()
	s := newResidentService(t, &residentTestHandler{id: "resident-1", epoch: 1})
	_, d := residentControl(t, s, "t1", "D123", residentRequest, 1)
	accept(t, s, inbound{Kind: "command", EventID: "slash/t1", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Direct: true, Text: residentRequest})
	if _, err := s.ledger.next(ctx, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("redelivered slash command queued again: %v", err)
	}
	if err := s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	var commands, anchors int
	s.ledger.db.QueryRow(`SELECT (SELECT count(*) FROM inbox WHERE kind='command'),(SELECT count(*) FROM outbox)`).Scan(&commands, &anchors)
	if routes, derived := oneshotRows(t, s); commands != 1 || anchors != 1 || routes != 1 || derived != 1 {
		t.Fatalf("commands=%d anchors=%d routes=%d derived=%d", commands, anchors, routes, derived)
	}
}

func TestResidentMessageUnknownOrRejectedAnchorNeverQueues(t *testing.T) {
	for _, state := range []string{"unknown", "rejected"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			s := newResidentService(t, &residentTestHandler{id: "resident-1", epoch: 1})
			_, d := residentControl(t, s, "t1", "D123", residentRequest, 1)
			if err := s.ledger.delivered(ctx, d.ID, state, "", "synthetic", 0); err != nil {
				t.Fatal(err)
			}
			var aliases int
			s.ledger.db.QueryRow(`SELECT count(*) FROM aliases`).Scan(&aliases)
			if routes, derived := oneshotRows(t, s); routes != 0 || derived != 0 || aliases != 0 {
				t.Fatalf("%s anchor wrote routes=%d inbox=%d aliases=%d", state, routes, derived, aliases)
			}
			if _, err := s.ledger.outgoing(ctx); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("%s anchor scheduled a retry: %v", state, err)
			}
		})
	}
}

func TestResidentMessageOffBeforeRunIsIgnored(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &residentTestHandler{id: "resident-1", epoch: 1}
	s := newResidentService(t, h)
	_, d := residentControl(t, s, "t1", "D123", residentRequest, 1)
	h.set("resident-1", 0)
	if err := s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	eventually(t, func() bool {
		var state string
		s.ledger.db.QueryRow(`SELECT state FROM inbox WHERE kind='message'`).Scan(&state)
		return state == "ignored"
	})
	cancel()
	<-done
	h.testHandler.mu.Lock()
	calls := len(h.calls)
	h.testHandler.mu.Unlock()
	if calls != 0 || countState(t, s.ledger, "outbox", "pending") != 0 {
		t.Fatalf("Resident woke after Off: calls=%d", calls)
	}
}

func TestResidentMessageRunsInAnchorThread(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &residentTestHandler{id: "resident-1", epoch: 1}
	s := newResidentService(t, h)
	_, d := residentControl(t, s, "t1", "D123", residentRequest, 1)
	if err := s.ledger.delivered(ctx, d.ID, "accepted", "200", "", 0); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.foreground(ctx) }()
	eventually(t, func() bool {
		var state string
		s.ledger.db.QueryRow(`SELECT state FROM inbox WHERE kind='message'`).Scan(&state)
		return state == "done"
	})
	cancel()
	<-done
	h.testHandler.mu.Lock()
	calls := append([]string(nil), h.calls...)
	h.testHandler.mu.Unlock()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "resident-1:") || !strings.HasSuffix(calls[0], residentRequestBody) {
		t.Fatalf("calls %q", calls)
	}
	var thread, user string
	if err := s.ledger.db.QueryRow(`SELECT thread,user_id FROM outbox WHERE state='pending' AND text='Resident answer'`).Scan(&thread, &user); err != nil {
		t.Fatal(err)
	}
	if thread != "200" || user != "" {
		t.Fatalf("answer thread=%q user=%q", thread, user)
	}
}

func TestResidentBodyKeepsWhitespace(t *testing.T) {
	for text, want := range map[string]string{
		"resident message hi":          "hi",
		" resident\tmessage\n a  b \n": "a  b \n",
		"resident messages hi":         "",
		"residentmessage hi":           "",
		"resident status":              "",
	} {
		got, ok := residentBody(text)
		if got != want || ok != (want != "") {
			t.Fatalf("%q -> %q %t", text, got, ok)
		}
	}
}
