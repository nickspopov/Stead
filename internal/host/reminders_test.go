package host_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// A due reminder reaches clients and the owner's next turn, and no model runs
// for it: not when it is due, not when the owner answers it.
func TestDueReminderRunsNoModel(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []string
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, lastUser(r))
		return provider.Result{Text: "ok"}, nil
	}}, "")
	hub := engine.NewHub()
	f.e.Observer = hub
	conv := f.create(t, "create", "reminded")
	resident, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.e.Store.SetConversationBackground(ctx, conv, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, id := range []string{conv, resident} {
		if _, _, err = f.e.Store.CreateReminder(ctx, id, "decide on "+id, now); err != nil {
			t.Fatal(err)
		}
	}
	sub, _ := hub.Subscribe(hub.Seq(), 64)
	defer sub.Close()
	for range 2 {
		if err = f.h.CheckReminders(ctx, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	shown, err := f.e.Store.ShownReminders(ctx, "")
	if err != nil || len(shown) != 2 {
		t.Fatal(shown, err)
	}
	r := shown[0]
	if r.ConversationID != conv {
		r = shown[1]
	}
	done := host.ReminderRequest{RequestID: "done", Type: host.CommandReminderDone, ConversationID: conv, ReminderID: r.ID, Revision: r.Revision}
	if receipt, err := f.h.AnswerReminder(ctx, done); err != nil || receipt.Status != host.ReceiptSettled || receipt.Duplicate {
		t.Fatal(receipt, err)
	}
	if receipt, err := f.h.AnswerReminder(ctx, done); err != nil || !receipt.Duplicate {
		t.Fatal(receipt, err)
	}
	snooze := host.ReminderRequest{RequestID: "late", Type: host.CommandReminderSnooze, ConversationID: conv, ReminderID: r.ID, Revision: r.Revision, Until: now.Add(time.Hour)}
	if _, err = f.h.AnswerReminder(ctx, snooze); !errors.Is(err, host.ErrConflict) {
		t.Fatal("a snooze after Done:", err)
	}
	snooze.RequestID, snooze.Until = "past", now.Add(-time.Hour)
	if _, err = f.h.AnswerReminder(ctx, snooze); !errors.Is(err, host.ErrInvalid) {
		t.Fatal("a snooze into the past:", err)
	}
	// The task scheduler of the fixture polls every 5 ms: give it time to start anything it wrongly could.
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(requests) != 0 {
		t.Fatal("a model ran:", requests)
	}
	mu.Unlock()
	due := 0
	for len(sub.Events()) > 0 {
		event := <-sub.Events()
		switch event.Kind {
		case engine.EventReminderDue:
			due++
		case engine.EventSnapshotInvalidate:
		default:
			t.Fatalf("unexpected event %+v", event)
		}
	}
	if due != 2 {
		t.Fatalf("%d reminder.due events, want 2", due)
	}
	for _, id := range []string{conv, resident} {
		if pending, _, err := f.h.QueueCounts(ctx, id); err != nil || pending != 0 {
			t.Fatal(pending, err)
		}
		if run, _, err := f.e.Store.LatestRun(ctx, id); err != nil || run != "" {
			t.Fatal(run, err)
		}
	}

	// The next owner message tells the model, also after Done.
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "say", ConversationID: conv, Text: "ok, let's do it"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "say", "completed")
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 || !strings.HasPrefix(requests[0], "ok, let's do it\n\n[host reminder]") || !strings.Contains(requests[0], "decide on "+conv) || strings.Contains(requests[0], resident) {
		t.Fatalf("requests %q", requests)
	}
}

// Off fences work, not the owner's own reminders.
func TestReminderOfAnOffResidentIsShownAndAnswered(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, _, err = f.e.Store.CreateReminder(ctx, id, "text", now); err != nil {
		t.Fatal(err)
	}
	state, err := f.e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{store.ResidentOn, store.ResidentStopping}, {store.ResidentStopping, store.ResidentOff}} {
		if err = f.e.Store.TransitionResident(ctx, id, state.Epoch, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.h.CheckReminders(ctx, now); err != nil {
		t.Fatal(err)
	}
	shown, err := f.e.Store.ShownReminders(ctx, id)
	if err != nil || len(shown) != 1 {
		t.Fatal(shown, err)
	}
	if _, err = f.h.KickOffReminder(ctx, host.KickOffRequest{RequestID: "k", ConversationID: id, ReminderID: shown[0].ID, Revision: shown[0].Revision, Mode: host.ModeFollowUp, ResidentEpoch: state.Epoch}); !errors.Is(err, engine.ErrResidentOff) {
		t.Fatal("an Off Resident was started:", err)
	}
	until := now.Add(time.Hour)
	if _, err = f.h.AnswerReminder(ctx, host.ReminderRequest{RequestID: "s", Type: host.CommandReminderSnooze, ConversationID: id, ReminderID: shown[0].ID, Revision: shown[0].Revision, Until: until}); err != nil {
		t.Fatal(err)
	}
	if r, err := f.e.Store.Reminder(ctx, shown[0].ID); err != nil || r.State != store.ReminderWaiting || r.DueNS != until.UnixNano() {
		t.Fatal(r, err)
	}
}

type kickFixture struct {
	*fixture
	conv string
}

func (f kickFixture) shown(t *testing.T, text string) store.Reminder {
	t.Helper()
	ctx, now := context.Background(), time.Now()
	r, _, err := f.e.Store.CreateReminder(ctx, f.conv, text, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.h.CheckReminders(ctx, now); err != nil {
		t.Fatal(err)
	}
	return f.now(t, r)
}

func (f kickFixture) now(t *testing.T, r store.Reminder) store.Reminder {
	t.Helper()
	r, err := f.e.Store.Reminder(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f kickFixture) kick(request string, r store.Reminder, mode string) (host.Receipt, error) {
	return f.h.KickOffReminder(context.Background(), host.KickOffRequest{RequestID: request, ConversationID: f.conv, ReminderID: r.ID, Revision: r.Revision, Mode: mode})
}

func (f kickFixture) sent(t *testing.T, text string) int {
	t.Helper()
	messages, err := f.e.Store.Messages(context.Background(), f.conv)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range messages {
		if m.Role == "user" && m.Text == "Let's do this: "+text && m.Source.Kind == "owner" {
			n++
		}
	}
	return n
}

// Kick off is one owner message per showing, whatever is clicked or refused.
func TestKickOffSubmitsOneOwnerMessage(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []string
	f := kickFixture{fixture: newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, lastUser(r))
		return provider.Result{Text: "ok"}, nil
	}}, "")}
	f.conv = f.create(t, "create", "kicked")

	r := f.shown(t, "renew the certificate")
	var wg sync.WaitGroup
	ids := []string{"kick-a", "kick-b", "kick-c", "kick-d"}
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.kick(id, r, []string{host.ModeFollowUp, host.ModeSteer}[i%2])
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "kick-a", "completed")
	if again, err := f.kick("kick-a", r, host.ModeFollowUp); err != nil || !again.Duplicate {
		t.Fatal(again, err)
	}
	if n, state := f.sent(t, r.Text), f.now(t, r).State; n != 1 || state != store.ReminderDone {
		t.Fatal(n, state)
	}
	mu.Lock()
	if len(requests) != 1 || !strings.Contains(requests[0], "with Kick off on the reminder you set (id "+r.ID) || strings.Contains(requests[0], "marked it done") {
		t.Fatalf("%q", requests)
	}
	mu.Unlock()

	// An answer given first wins: a stale card sends nothing.
	r = f.shown(t, "answered elsewhere")
	if _, err := f.h.AnswerReminder(ctx, host.ReminderRequest{RequestID: "done", Type: host.CommandReminderDone, ConversationID: f.conv, ReminderID: r.ID, Revision: r.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.kick("kick-stale", r, host.ModeFollowUp); !errors.Is(err, host.ErrConflict) {
		t.Fatal(err)
	}

	// A refused message leaves the reminder open, and a new click works.
	r = f.shown(t, "try twice")
	restore := f.refuse(t, "tasks.sqlite", "BEFORE INSERT ON work")
	if _, err := f.kick("kick-refused", r, host.ModeSteer); err == nil {
		t.Fatal("no error")
	}
	restore()
	refused := r
	if r = f.now(t, r); r.State != store.ReminderShown {
		t.Fatal(r)
	}
	if _, err := f.kick("kick-again", r, host.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "kick-again", "completed")
	if n, state := f.sent(t, r.Text), f.now(t, r).State; n != 1 || state != store.ReminderDone {
		t.Fatal(n, state)
	}
	// The refused click never turns into an accepted one.
	if _, err := f.kick("kick-refused", refused, host.ModeSteer); !errors.Is(err, host.ErrConflict) {
		t.Fatal(err)
	}

	// The message was admitted and its receipt lost: the same request finds it.
	r = f.shown(t, "receipt lost")
	restore = f.refuse(t, "state.sqlite", "BEFORE INSERT ON state WHEN NEW.key='host/v1/request/kick-unwritten'")
	if got, err := f.kick("kick-unwritten", r, host.ModeFollowUp); !errors.Is(err, host.ErrUnknown) {
		t.Fatal("acknowledged without a receipt:", got, err)
	}
	restore()
	again, err := f.kick("kick-unwritten", r, host.ModeFollowUp)
	if err != nil || again.WorkID == "" || !again.Duplicate {
		t.Fatal(again, err)
	}
	if got, err := f.h.Receipt(ctx, "kick-unwritten"); err != nil || got.CommandID != again.CommandID || got.WorkID != again.WorkID {
		t.Fatal(got, err)
	}
	waitWork(t, f.h, "kick-unwritten", "completed")
	if n := f.sent(t, r.Text); n != 1 {
		t.Fatal(n)
	}
}

// A message lost between the click and history brings the reminder back.
func TestLostKickOffReopensTheReminder(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 4)}
	f := kickFixture{fixture: newFixture(t, p, "")}
	f.conv = f.create(t, "create", "stopped")

	// Stop drops the queued message while another run is active.
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "busy", ConversationID: f.conv, Text: "block: work"}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	r := f.shown(t, "dropped before it was stored")
	if _, err := f.kick("kick-stop", r, host.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	if err := f.h.CheckReminders(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := f.now(t, r); got.State != store.ReminderStarting {
		t.Fatal("a queued message is not lost:", got)
	}
	// No other answer gets between the click and the message.
	starting := f.now(t, r)
	for _, revision := range []int64{r.Revision, starting.Revision} {
		if _, err := f.h.AnswerReminder(ctx, host.ReminderRequest{RequestID: fmt.Sprint("late-", revision), Type: host.CommandReminderSnooze, ConversationID: f.conv, ReminderID: r.ID, Revision: revision, Until: time.Now().Add(time.Hour)}); !errors.Is(err, host.ErrConflict) {
			t.Fatal(err)
		}
	}
	if got, err := f.e.Store.CancelReminder(ctx, r.ID); err != nil || got.State != store.ReminderStarting {
		t.Fatal(got, err)
	}
	if _, err := f.h.Stop(ctx, host.StopRequest{RequestID: "stop", ConversationID: f.conv}); err != nil {
		t.Fatal(err)
	}
	// A worker may still be giving the cancelled item back; a later check settles it.
	for deadline := time.Now().Add(10 * time.Second); f.now(t, r).State == store.ReminderStarting && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if err := f.h.CheckReminders(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.now(t, r); got.State != store.ReminderShown || got.ShownNS != r.ShownNS || f.sent(t, r.Text) != 0 {
		t.Fatal(got, f.sent(t, r.Text))
	}

	// The host died after the reservation, before the message was admitted.
	r = f.now(t, r)
	if _, err := f.e.Store.KickOffReminder(ctx, f.conv, r.ID, r.Revision); err != nil {
		t.Fatal(err)
	}
	if err := f.h.CheckReminders(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The interrupted click, repeated, says the truth: nothing was sent.
	if _, err := f.kick("kick-died", r, host.ModeFollowUp); !errors.Is(err, host.ErrConflict) {
		t.Fatal(err)
	}
	if r = f.now(t, r); r.State != store.ReminderShown {
		t.Fatal(r)
	}
	close(p.release)
	if _, err := f.kick("kick-last", r, host.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "kick-last", "completed")
	if n, state := f.sent(t, r.Text), f.now(t, r).State; n != 1 || state != store.ReminderDone {
		t.Fatal(n, state)
	}
}

// refuse makes every such change of a database fail until the returned call.
func (f *fixture) refuse(t *testing.T, file, change string) func() {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.home, file)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TRIGGER refuse " + change + " BEGIN SELECT RAISE(ABORT,'injected fault'); END"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := db.Exec("DROP TRIGGER refuse"); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}
