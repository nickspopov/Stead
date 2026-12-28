package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// A claimed message that returns to the queue was never read.
func TestRequeuedMessageOfDeletedSenderIsWithdrawn(t *testing.T) {
	ctx := context.Background()
	for name, requeue := range map[string]func(*Service, work) error{
		"busy": func(s *Service, w work) error {
			return s.requeueBusy(ctx, w)
		},
		"startup": func(s *Service, _ work) error { return s.recoverExecutions(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			s, engine := openStoring(t)
			recipient, sender := siblings(t, s, "kickoff")
			runs := engine.count()
			message(t, s, sender.ID, recipient.ID, "unread")
			w := claimOne(t, s)
			deleteChild(t, s, sender.ID)
			var requeued bool // keeps an earlier release from running it after a crash
			if err := s.db.QueryRow(`SELECT requeued FROM work WHERE id=? AND status='running'`, w.id).Scan(&requeued); err != nil || !requeued {
				t.Fatalf("claimed message requeued=%v %v", requeued, err)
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
	_, sender := siblings(t, s, "kickoff")
	owed := message(t, s, sender.ID, "root", "fail")
	settle(t, s)
	deleteChild(t, s, sender.ID)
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
	if len(received) != 0 {
		t.Fatalf("repeated %d", len(received))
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
			if _, err := s.claim(ctx); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("taken message claimed: %v", err)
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

type unreadableReceipts struct {
	*storingEngine
	unreadable string // work ID
}

func (e *unreadableReceipts) InputReceipt(ctx context.Context, key string) (string, string, error) {
	if key == "task:"+e.unreadable {
		return "", "", errors.New("engine receipt unavailable")
	}
	return e.storingEngine.InputReceipt(ctx, key)
}

func openUnreadable(t *testing.T) (*Service, *unreadableReceipts) {
	t.Helper()
	s, storing := openStoring(t)
	e := &unreadableReceipts{storingEngine: storing}
	s.cfg.Engine = e
	return s, e
}

func TestDeleteFailsOnUnreadableReceipt(t *testing.T) {
	s, engine := openUnreadable(t)
	recipient, sender := siblings(t, s, "kickoff")
	id := message(t, s, sender.ID, recipient.ID, "queued")
	engine.unreadable = id
	if err := s.Delete(context.Background(), "root", sender.ID); err == nil || rowStatus(t, s, id) != "pending" {
		t.Fatalf("deleted with an unreadable receipt: %v, message %s", err, rowStatus(t, s, id))
	}
	engine.unreadable = ""
	deleteChild(t, s, sender.ID)
	if status := rowStatus(t, s, id); status != "gone" {
		t.Fatalf("message %s", status)
	}
}

// A busy retry whose receipt cannot be read neither runs the message nor holds
// up its recipient, whether a stop comes before or after it.
func TestBusyRetryWithUnreadableReceipt(t *testing.T) {
	ctx := context.Background()
	stops := map[string]func(s *Service, child string) error{
		"none":              func(*Service, string) error { return nil },
		"conversation":      func(s *Service, child string) error { return s.CancelConversation(ctx, child) },
		"root conversation": func(s *Service, _ string) error { return s.CancelConversation(ctx, "root") },
		"subtree":           func(s *Service, _ string) error { _, _, err := s.StopSubtree(ctx, "root"); return err },
		"cancel":            func(s *Service, child string) error { return s.Cancel(ctx, "root", child) },
		"fence":             func(s *Service, child string) error { return s.FenceConversation(ctx, child) },
	}
	for name, stop := range stops {
		for i := range 4 {
			stopFirst, toRoot := i&1 == 0, i&2 == 0
			t.Run(fmt.Sprintf("%s/first=%v/root=%v", name, stopFirst, toRoot), func(t *testing.T) {
				s, engine := openUnreadable(t)
				child, sender := siblings(t, s, "kickoff")
				recipient := child.ID
				if toRoot {
					recipient = "root"
				}
				id := message(t, s, sender.ID, recipient, "withdrawn")
				w := claimOne(t, s)
				deleteChild(t, s, sender.ID)
				engine.unreadable = id
				if stopFirst {
					if err := stop(s, child.ID); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.requeueBusy(ctx, w); err != nil {
					t.Fatal(err)
				}
				if !stopFirst {
					if err := stop(s, child.ID); err != nil {
						t.Fatal(err)
					}
				}
				if status := rowStatus(t, s, id); status != "cancelled" {
					t.Fatalf("message %s", status)
				}
				if status := agentStatusOf(t, s, "root", child.ID); status == "pending" || status == "running" || unsettled(t, s, "root") {
					t.Fatalf("recipient %s, unsettled %v", status, unsettled(t, s, "root"))
				}
				// The receipt stays unreadable while everyone goes on.
				start(t, s)
				conversations := []string{"root", "other root"}
				if status := agentStatusOf(t, s, "root", child.ID); status != "cancelled" {
					conversations = append(conversations, child.ID)
				}
				for _, conversation := range conversations {
					input, err := s.Enqueue(ctx, conversation, "owner", "owner input", store.Source{Kind: "owner", Via: "local"})
					if err != nil {
						t.Fatal(err)
					}
					eventually(t, func() bool { return rowStatus(t, s, input.ID) == "completed" })
				}
				engine.fakeEngine.mu.Lock()
				defer engine.fakeEngine.mu.Unlock()
				for _, c := range engine.calls {
					if c.text == "withdrawn" {
						t.Fatal("withdrawn message ran")
					}
				}
			})
		}
	}
}

func TestMessageKeyNeverMakesACompletionNotice(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	s.cfg.DeleteConversation = func(context.Context, string) error { return nil }
	recipient, err := s.Spawn(ctx, "root", "recipient", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	kickoff := claimOne(t, s)
	sender, err := s.Spawn(ctx, "root", "sender", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Send(ctx, sender.ID, recipient.ID, "Completion:weekly", "unread")
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, kickoff)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if n := noticesOf(t, s, "[subagent-done recipient]"); len(n) != 1 {
		t.Fatalf("a queued message deferred the completion: %q", n)
	}
	if w, err := s.claimLane(ctx, true); err != nil || w.conv != "root" {
		t.Fatalf("coordination lane claimed %+v %v", w, err)
	}
	if w, err := s.claimLane(ctx, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("coordination lane claimed a message: %+v %v", w, err)
	}
	deleteChild(t, s, sender.ID)
	if status := rowStatus(t, s, m.ID); status != "gone" {
		t.Fatalf("unread message %s", status)
	}
}

func TestWithdrawnMessageRestoresTheLastOutcome(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	recipient, first := siblings(t, s, "kickoff")
	// withdraw queues a message of a new sibling and deletes the sibling.
	withdraw := func(name string) Agent {
		t.Helper()
		sibling, err := s.Spawn(ctx, "root", name, "kickoff")
		if err != nil {
			t.Fatal(err)
		}
		settle(t, s)
		message(t, s, sibling.ID, recipient.ID, "unread")
		deleteChild(t, s, sibling.ID)
		a, err := s.Observe(ctx, "root", recipient.ID)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	failed := message(t, s, first.ID, recipient.ID, "fail")
	settle(t, s)
	deleteChild(t, s, first.ID)
	if a := withdraw("second"); a.Status != "failed" || a.Error != "provider failed" || a.Result != "" {
		t.Fatalf("after a failed message %+v", a)
	}
	// An earlier release deleted that turn with its sender.
	if _, err := s.db.Exec(`DELETE FROM work WHERE id=?`, failed); err != nil {
		t.Fatal(err)
	}
	if a := withdraw("third"); a.Status != "interrupted" || a.Error != "provider failed" {
		t.Fatalf("without evidence %+v", a)
	}
	// The turn on its own child's notice is the outcome of a nested parent.
	nested, err := s.Spawn(ctx, recipient.ID, "nested", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if err = s.Delete(ctx, recipient.ID, nested.ID); err != nil {
		t.Fatal(err)
	}
	if a := withdraw("fourth"); a.Status != "completed" || a.Error != "" || !strings.Contains(a.Result, `Subagent "nested"`) {
		t.Fatalf("after a nested notice %+v", a)
	}
}

func TestWithdrawnMessageOfAgentStoppedBeforeItsFirstTurn(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	s.cfg.DeleteConversation = func(context.Context, string) error { return nil }
	recipient, err := s.Spawn(ctx, "root", "recipient", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := s.Spawn(ctx, "root", "sender", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CancelConversation(ctx, recipient.ID); err != nil {
		t.Fatal(err)
	}
	message(t, s, sender.ID, recipient.ID, "unread")
	deleteChild(t, s, sender.ID)
	if a, err := s.Observe(ctx, "root", recipient.ID); err != nil || a.Status != "interrupted" || a.Error != "conversation stopped" {
		t.Fatalf("%+v %v", a, err)
	}
	message(t, s, "root", recipient.ID, "again")
	settle(t, s)
	if status := agentStatusOf(t, s, "root", recipient.ID); status != "completed" {
		t.Fatalf("new work after the stop: %s", status)
	}
}
