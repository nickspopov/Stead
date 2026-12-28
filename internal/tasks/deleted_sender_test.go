package tasks

import (
	"context"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// siblings are two children of root whose kickoffs have finished.
func siblings(t *testing.T, s *Service, kickoff string) (recipient, sender Agent) {
	t.Helper()
	s.cfg.DeleteConversation = func(context.Context, string) error { return nil }
	recipient, err := s.Spawn(context.Background(), "root", "recipient", kickoff)
	if err != nil {
		t.Fatal(err)
	}
	if sender, err = s.Spawn(context.Background(), "root", "sender", "kickoff"); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	return recipient, sender
}

func message(t *testing.T, s *Service, from, to, text string) string {
	t.Helper()
	ctx := withRunOrigin(context.Background(), from, store.Source{RequestID: "request-of-" + text})
	m, err := s.Send(ctx, from, to, text, text)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func deleteChild(t *testing.T, s *Service, child string) {
	t.Helper()
	if err := s.Delete(context.Background(), "root", child); err != nil {
		t.Fatal(err)
	}
}

func rowStatus(t *testing.T, s *Service, id string) string {
	t.Helper()
	var status string
	if err := s.db.QueryRow(`SELECT COALESCE((SELECT status FROM work WHERE id=?),'gone')`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func noticesOf(t *testing.T, s *Service, label string) (out []string) {
	t.Helper()
	for _, n := range parentNotices(t, s, "root") {
		if strings.HasPrefix(n, label) {
			out = append(out, n)
		}
	}
	return out
}

func waitEndedOrigins(t *testing.T, s *Service, conversation string) string {
	t.Helper()
	var origins string
	if err := s.db.QueryRow(`SELECT COALESCE(group_concat(COALESCE(json_extract(source,'$.origin_request_id'),'none')),'') FROM work WHERE conversation_id=? AND prompt=?`, conversation, WaitEnded).Scan(&origins); err != nil {
		t.Fatal(err)
	}
	return origins
}

func TestRecipientOfDeletedSenderIsWokenWithItsOrigin(t *testing.T) {
	s, engine := openCommands(t, "")
	engine.set("conv-1", true)
	recipient, sender := siblings(t, s, "kickoff")
	message(t, s, sender.ID, recipient.ID, "fyi")
	settle(t, s)
	deleteChild(t, s, sender.ID)
	if status := agentStatusOf(t, s, "root", recipient.ID); status != "waiting" {
		t.Fatalf("status %q", status)
	}
	engine.set(recipient.ID, false)
	if err := s.wakeWaiting(context.Background()); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if origins := waitEndedOrigins(t, s, recipient.ID); origins != "request-of-fyi" {
		t.Fatalf("wake origins %q", origins)
	}
	if n := noticesOf(t, s, "[subagent-done recipient]"); len(n) != 1 || unsettled(t, s, "root") {
		t.Fatalf("notices %q", n)
	}
}

// An earlier release deleted the row that the wait names.
func TestOrphanedWaitEndsOnceAfterRestart(t *testing.T) {
	s, engine := openCommands(t, "")
	engine.set("conv-1", true)
	recipient, sender := siblings(t, s, "kickoff")
	id := message(t, s, sender.ID, recipient.ID, "fyi")
	settle(t, s)
	if _, err := s.db.Exec(`DELETE FROM work WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	engine.set(recipient.ID, false)
	for range 2 {
		s = reopen(t, s)
		start(t, s)
		eventually(t, func() bool { return !unsettledNow(t, s, "root") })
		if n := noticesOf(t, s, "[subagent-done recipient]"); len(n) != 1 {
			t.Fatalf("notices %q", n)
		}
		if origins := waitEndedOrigins(t, s, recipient.ID); origins != "none" {
			t.Fatalf("wake origins %q", origins)
		}
	}
	engine.fakeEngine.mu.Lock()
	defer engine.fakeEngine.mu.Unlock()
	turns := []string{}
	for _, c := range engine.calls {
		if c.conv == recipient.ID {
			turns = append(turns, c.text)
		}
	}
	if strings.Join(turns, "|") != "kickoff|fyi|"+WaitEnded {
		t.Fatalf("turns %q", turns)
	}
}

func unsettledNow(t *testing.T, s *Service, conversation string) bool {
	t.Helper()
	unsettled, err := s.HasUnsettledChildren(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	return unsettled
}

func TestDeletingSenderKeepsAnswerToParentInRunningTurn(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	recipient, sender := siblings(t, s, "kickoff")
	message(t, s, sender.ID, recipient.ID, "fyi")
	w := claimOne(t, s)
	message(t, s, "root", recipient.ID, "question")
	steered, err := s.SteerExcept(ctx, recipient.ID, "task:"+w.id, func(string, string, store.Source, *FinalDelivery) error { return nil })
	if err != nil || !steered {
		t.Fatalf("steered %v %v", steered, err)
	}
	deleteChild(t, s, sender.ID)
	s.execute(ctx, w)
	if err = s.LastError(); err != nil {
		t.Fatal(err)
	}
	// The finished turn still owes its notice when the deletion is retried.
	deleteChild(t, s, sender.ID)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if n := noticesOf(t, s, "[subagent-done recipient]"); len(n) != 2 || !strings.Contains(n[1], "answer:fyi") {
		t.Fatalf("notices %q", n)
	}
}

func TestWithdrawnMessageRestoresRecipientStatus(t *testing.T) {
	for _, test := range []struct{ kickoff, status, err string }{{"kickoff", "completed", ""}, {"fail", "failed", "provider failed"}} {
		t.Run(test.status, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openCommands(t, "")
			recipient, sender := siblings(t, s, test.kickoff)
			expect := func(step, status string) {
				t.Helper()
				a, err := s.Observe(ctx, "root", recipient.ID)
				if err != nil || a.Status != status || status != "pending" && a.Error != test.err {
					t.Fatalf("%s: %+v %v", step, a, err)
				}
			}
			unread := message(t, s, sender.ID, recipient.ID, "unread")
			other := message(t, s, "root", recipient.ID, "other")
			deleteChild(t, s, sender.ID)
			if status := rowStatus(t, s, unread); status != "gone" {
				t.Fatalf("unread message %s", status)
			}
			expect("other work queued", "pending")
			if _, err := s.db.Exec(`DELETE FROM work WHERE id=?`, other); err != nil {
				t.Fatal(err)
			}
			// What an earlier release left behind.
			s = reopen(t, s)
			start(t, s)
			expect("restart", test.status)

			if err := s.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			second, err := s.Spawn(ctx, "root", "second", "kickoff")
			if err != nil {
				t.Fatal(err)
			}
			message(t, s, second.ID, recipient.ID, "last")
			expect("queued", "pending")
			deleteChild(t, s, second.ID)
			expect("last message withdrawn", test.status)
		})
	}
}

func TestDeleteKeepsOnlyWorkItsRecipientOwns(t *testing.T) {
	s, _ := openCommands(t, "")
	recipient, sender := siblings(t, s, "kickoff")
	for _, row := range []struct {
		id, key, status  string
		notify, notified int
	}{
		{"kept-running", "a", "running", 0, 0},
		{"kept-cancelling", "b", "cancelling", 0, 0},
		{"kept-receipt", "c", "receipt_unknown", 0, 0},
		{"kept-steered", "d", "awaiting_response", 0, 0},
		{"kept-unnotified", "e", "failed", 2, 0},
		{"kept-deferred", "f", "completed", 0, 1},
		{"kept-notice", "completion:g", "pending", 1, 0},
		{"unread", "h", "pending", 0, 0},
		{"finished", "i", "completed", 0, 0},
		{"notified", "j", "completed", 2, 1},
		{"cancelled", "k", "cancelled", 1, 0},
	} {
		if _, err := s.db.Exec(`INSERT INTO work(id,sender_id,conversation_id,dedup_key,prompt,status,notify_parent,notified,scheduled_ns,created_ns) VALUES(?,?,?,?,'m',?,?,?,1,1)`, row.id, sender.ID, recipient.ID, row.key, row.status, row.notify, row.notified); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE agents SET deferred_work='kept-deferred' WHERE id=?`, recipient.ID); err != nil {
		t.Fatal(err)
	}
	deleteChild(t, s, sender.ID)
	var kept string
	if err := s.db.QueryRow(`SELECT group_concat(id) FROM (SELECT id FROM work WHERE sender_id=? AND conversation_id=? ORDER BY id)`, sender.ID, recipient.ID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != "kept-cancelling,kept-deferred,kept-notice,kept-receipt,kept-running,kept-steered,kept-unnotified" {
		t.Fatalf("kept %s", kept)
	}
}

// A claimed message that returns to the queue was never read.
func TestRequeuedMessageOfDeletedSenderIsWithdrawn(t *testing.T) {
	ctx := context.Background()
	for name, requeue := range map[string]func(*Service, work) error{
		"busy":    func(s *Service, w work) error { return s.requeueBusy(ctx, w) },
		"startup": func(s *Service, _ work) error { return s.recoverExecutions(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			s, engine := openStoring(t)
			recipient, sender := siblings(t, s, "kickoff")
			runs := engine.count()
			message(t, s, sender.ID, recipient.ID, "unread")
			w := claimOne(t, s)
			deleteChild(t, s, sender.ID)
			if status := rowStatus(t, s, w.id); status != "running" {
				t.Fatalf("claimed message %s", status)
			}
			if err := requeue(s, w); err != nil {
				t.Fatal(err)
			}
			if status := rowStatus(t, s, w.id); status != "gone" {
				t.Fatalf("requeued message %s", status)
			}
			if status := agentStatusOf(t, s, "root", recipient.ID); status != "completed" || engine.count() != runs {
				t.Fatalf("status %s, runs %d", status, engine.count()-runs)
			}
		})
	}
}

func TestStopSettlesRunningMessageOfDeletedSender(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	recipient, sender := siblings(t, s, "kickoff")
	message(t, s, sender.ID, recipient.ID, "fyi")
	w := claimOne(t, s)
	deleteChild(t, s, sender.ID)
	if err := s.CancelConversation(ctx, recipient.ID); err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	if status := rowStatus(t, s, w.id); status != "cancelled" || s.LastError() != nil {
		t.Fatalf("status %s, error %v", status, s.LastError())
	}
}

// A child's message to its parent carries the parent's destination, so a
// failed turn on it owes the owner a delivery.
func TestDeletingSenderKeepsOwedDelivery(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	recipient, sender := siblings(t, s, "kickoff")
	internal := message(t, s, sender.ID, recipient.ID, "fail")
	owed := message(t, s, sender.ID, "root", "fail")
	settle(t, s)
	deleteChild(t, s, sender.ID)
	if status := rowStatus(t, s, internal); status != "gone" {
		t.Fatalf("turn without a destination %s", status)
	}
	d, err := s.claimDelivery(ctx)
	if err != nil || d.ID != owed || d.Destination != "root" || d.Error != "provider failed" {
		t.Fatalf("pending delivery %+v %v", d, err)
	}
	deleteChild(t, s, sender.ID)
	received := make(chan Delivery, 2)
	s.cfg.Deliver = func(_ context.Context, d Delivery) error { received <- d; return nil }
	s = reopen(t, s)
	start(t, s)
	if again := <-received; again != d {
		t.Fatalf("delivering %+v, after restart %+v", d, again)
	}
	eventually(t, func() bool {
		var status string
		return s.db.QueryRow(`SELECT delivery_status FROM work WHERE id=?`, owed).Scan(&status) == nil && status == "delivered"
	})
	deleteChild(t, s, sender.ID)
	if status := rowStatus(t, s, owed); status != "gone" || len(received) != 0 {
		t.Fatalf("delivered turn %s, repeated %d", status, len(received))
	}
}

// The engine stored the input, but the steering commit was lost.
func TestDeleteKeepsMessageARunAlreadyTook(t *testing.T) {
	for name, claimed := range map[string]bool{"queued": false, "claimed": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
			s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
			recipient, sender := siblings(t, s, "kickoff")
			runs := engine.count()
			id := message(t, s, sender.ID, recipient.ID, "taken")
			var w work
			if claimed {
				w = claimOne(t, s)
			}
			steering, stop := context.WithCancel(ctx)
			if _, err := s.SteerExcept(steering, recipient.ID, "owner-input", func(key, _ string, _ store.Source, _ *FinalDelivery) error {
				engine.receipts[key] = "running"
				stop()
				return nil
			}); err == nil {
				t.Fatal("steering committed")
			}
			deleteChild(t, s, sender.ID)
			if claimed {
				if err := s.requeueBusy(ctx, w); err != nil {
					t.Fatal(err)
				}
			}
			for _, step := range []struct{ receipt, status string }{{"running", "awaiting_response"}, {"completed", "completed"}} {
				engine.receipts["task:"+id] = step.receipt
				if err := s.reconcileSteering(ctx, false); err != nil {
					t.Fatal(err)
				}
				if status := rowStatus(t, s, id); status != step.status {
					t.Fatalf("receipt %s: message %s", step.receipt, status)
				}
			}
			if status := agentStatusOf(t, s, "root", recipient.ID); status != "completed" || engine.count() != runs {
				t.Fatalf("status %s, runs %d", status, engine.count()-runs)
			}
		})
	}
}
