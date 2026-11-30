package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func steeringRoot(t *testing.T, s *Service) (queued, route) {
	t.Helper()
	e := event("root", "100", "", "first")
	accept(t, s, e)
	r, err := s.resolve(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.ledger.next(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ledger.claim(context.Background(), q, r); err != nil || !ok {
		t.Fatalf("claim %t %v", ok, err)
	}
	return q, r
}

func TestDeliveryRootDoesNotChangeStatusOrChannelThreads(t *testing.T) {
	s := newTestService(t, &testHandler{}, "https://slack.com/api/")
	s.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
		var p map[string]any
		json.NewDecoder(req.Body).Decode(&p)
		channel, _ := p["channel"].(string)
		if channel == "" {
			channel, _ = p["channel_id"].(string)
		}
		_, exists := p["thread_ts"]
		expected := channel == "C123" || req.URL.Path == "/api/agents.sessions.setStatus"
		if exists != expected {
			t.Errorf("unexpected placement %s %v", req.URL.Path, p)
		}
		return response(200, `{"ok":true,"ts":"500"}`), nil
	})
	for _, channel := range []string{"D123", "C123"} {
		for _, method := range []string{"chat.postMessage", "chat.postEphemeral", "files.completeUploadExternal", "agents.sessions.setStatus"} {
			_, err := s.api(context.Background(), method, s.cfg.BotToken, map[string]any{"channel": channel, "thread_ts": "100"})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestSteeringBatchesGroupCompletionAndFinalCutoff(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	root, r := steeringRoot(t, s)
	for i := 0; i < 18; i++ {
		accept(t, s, event(fmt.Sprint(i), fmt.Sprint(200+i), "", fmt.Sprint(i)))
	}
	next := s.steering(root, r)
	for i, want := range []int{16, 2, 0} {
		inputs, err := next(context.Background(), true)
		if err != nil || len(inputs) != want {
			t.Fatalf("batch %d length=%d error=%v", i, len(inputs), err)
		}
		if i == 0 && inputs[0].Text != "[Slack: DM]\n0" {
			t.Fatalf("steered input lacks the Slack header: %q", inputs[0].Text)
		}
	}
	accept(t, s, event("late", "300", "", "next turn"))
	inputs, err := next(context.Background(), false)
	if err != nil || len(inputs) != 0 {
		t.Fatal("final cutoff reopened")
	}
	if err = s.ledger.finish(context.Background(), root, "one answer", true); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "inbox", "done") != 19 || countState(t, s.ledger, "inbox", "pending") != 1 || countState(t, s.ledger, "outbox", "pending") != 1 {
		t.Fatal("group finish duplicated or lost inputs")
	}
}

func TestSteeringDoesNotStealHistoricalRouteAmendmentOrAfterNew(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	root, r := steeringRoot(t, s)
	old := route{ID: "old-route", Conversation: "old-conversation", Channel: r.Channel, Thread: "50"}
	if err := s.ledger.bind(context.Background(), "TOWNER/D123/50", old); err != nil {
		t.Fatal(err)
	}
	accept(t, s, event("old", "200", "50", "other conversation"))
	late := root.Event
	late.EventID = "late-file"
	late.Files = []Attachment{{ID: "FILE"}}
	accept(t, s, late)
	accept(t, s, event("before", "201", "", "included"))
	accept(t, s, inbound{Kind: "command", EventID: "slash/new", Workspace: "TOWNER", User: "UOWNER", Channel: "D123", Direct: true, Text: "  new \t  dm  "})
	accept(t, s, event("after", "202", "", "future conversation"))
	got, err := s.ledger.claimSteering(context.Background(), root, r)
	if err != nil || len(got) != 1 || got[0].Event.Text != "included" {
		t.Fatalf("wrong claims %+v %v", got, err)
	}
}

func TestPublicStopCancelsSteeredGroup(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	root, r := steeringRoot(t, s)
	accept(t, s, event("second", "200", "", "steer"))
	if _, err := s.ledger.claimSteering(context.Background(), root, r); err != nil {
		t.Fatal(err)
	}
	s.active = r.Conversation
	s.activeSeq = root.Seq
	if err := s.Stop(r.Conversation); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "inbox", "cancelled") != 2 {
		t.Fatal("Stop orphaned steering receipt")
	}
	if err := s.ledger.finish(context.Background(), root, "late", true); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "outbox", "pending") != 0 {
		t.Fatal("Stop leaked output")
	}
}

func TestSteeringGroupRecoversOneFinal(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	root, r := steeringRoot(t, s)
	accept(t, s, event("second", "200", "", "steer"))
	if _, err := s.ledger.claimSteering(context.Background(), root, r); err != nil {
		t.Fatal(err)
	}
	h := &recoverableTestHandler{testHandler: &testHandler{}, results: map[string]string{s.ledger.inputID(root.Seq): "combined answer", s.ledger.inputID(root.Seq + 1): "combined answer"}}
	s.handler = h
	if err := s.ledger.close(); err != nil {
		t.Fatal(err)
	}
	var err error
	s.ledger, err = openLedger(s.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "inbox", "done") != 2 || countState(t, s.ledger, "outbox", "pending") != 1 || len(h.lookedUp) != 1 {
		t.Fatal("steered final recovered more than once")
	}
}

type stopRecordingHandler struct {
	*testHandler
	cancelled []string
	cancelErr error
}

func (h *stopRecordingHandler) Cancel(id string) error {
	h.cancelled = append(h.cancelled, id)
	return h.cancelErr
}

func TestPublicStopCancelsInactiveConversationBackgroundWork(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	h := &stopRecordingHandler{testHandler: &testHandler{}}
	s.handler = h
	otherCancelled := false
	s.active = "other-conversation"
	s.activeCancel = func() { otherCancelled = true }
	if err := s.Stop("background-conversation"); err != nil {
		t.Fatal(err)
	}
	if len(h.cancelled) != 1 || h.cancelled[0] != "background-conversation" {
		t.Fatalf("inactive conversation not cancelled: %v", h.cancelled)
	}
	if otherCancelled {
		t.Fatal("Stop cancelled a different active conversation")
	}
}

func TestRouteStopCancelsInactiveConversationBackgroundWork(t *testing.T) {
	for _, hostFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("hostFails=%t", hostFails), func(t *testing.T) {
			s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
			root, r := steeringRoot(t, s)
			if err := s.ledger.finish(context.Background(), root, "finished", true); err != nil {
				t.Fatal(err)
			}
			h := &stopRecordingHandler{testHandler: &testHandler{}}
			if hostFails {
				h.cancelErr = fmt.Errorf("host unavailable")
			}
			s.handler = h
			otherCancelled := false
			s.active = "other-conversation"
			s.activeCancel = func() { otherCancelled = true }
			q := queued{Seq: root.Seq + 100, Event: inbound{Workspace: "TOWNER", Channel: r.Channel}}
			receipt, err := s.cancelRoute(context.Background(), q, r)
			if err != nil {
				t.Fatal(err)
			}
			if len(h.cancelled) != 1 || h.cancelled[0] != r.Conversation {
				t.Fatalf("inactive route not cancelled: %v", h.cancelled)
			}
			if otherCancelled {
				t.Fatal("route stop cancelled a different active conversation")
			}
			if strings.Contains(receipt, "host cancellation failed") != hostFails {
				t.Fatalf("incorrect stop receipt: %q", receipt)
			}
		})
	}
}

func TestRouteStopDoesNotCancelNewerRun(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	root, r := steeringRoot(t, s)
	h := &stopRecordingHandler{testHandler: &testHandler{}}
	s.handler = h
	activeCancelled := false
	s.active = r.Conversation
	s.activeSeq = root.Seq + 200
	s.activeCancel = func() { activeCancelled = true }
	q := queued{Seq: root.Seq + 100, Event: inbound{Workspace: "TOWNER", Channel: r.Channel}}
	if _, err := s.cancelRoute(context.Background(), q, r); err != nil {
		t.Fatal(err)
	}
	if activeCancelled || len(h.cancelled) != 0 {
		t.Fatalf("older route stop cancelled newer run: active=%t host=%v", activeCancelled, h.cancelled)
	}
}

func TestPublicStopReportsInactiveHostCancellationFailure(t *testing.T) {
	s := newTestService(t, &testHandler{}, apiFixture(t).URL+"/")
	h := &stopRecordingHandler{testHandler: &testHandler{}, cancelErr: fmt.Errorf("host unavailable")}
	s.handler = h
	if err := s.Stop("background-conversation"); err != h.cancelErr {
		t.Fatalf("Stop hid host error: %v", err)
	}
}
