package host_test

import (
	"context"
	"database/sql"
	"errors"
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
		if err = f.h.ShowDueReminders(ctx, now.Add(time.Second)); err != nil {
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
	if err = f.h.ShowDueReminders(ctx, now); err != nil {
		t.Fatal(err)
	}
	shown, err := f.e.Store.ShownReminders(ctx, id)
	if err != nil || len(shown) != 1 {
		t.Fatal(shown, err)
	}
	if _, err = f.h.KickOffReminder(ctx, host.KickOffRequest{RequestID: "k", ConversationID: id, ReminderID: shown[0].ID, Revision: shown[0].Revision, Mode: host.ModeFollowUp}); !errors.Is(err, engine.ErrResidentOff) {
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

// Kick off is one owner message per showing, whatever is clicked, retried or lost.
func TestKickOffSubmitsOneOwnerMessageAndCloses(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []string
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, lastUser(r))
		return provider.Result{Text: "ok"}, nil
	}}, "")
	conv := f.create(t, "create", "kicked")
	now := time.Now()
	shown := func(text string) store.Reminder {
		t.Helper()
		r, _, err := f.e.Store.CreateReminder(ctx, conv, text, now)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.h.ShowDueReminders(ctx, now); err != nil {
			t.Fatal(err)
		}
		if r, err = f.e.Store.Reminder(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
		return r
	}
	kick := func(request string, r store.Reminder, mode string) (host.Receipt, error) {
		return f.h.KickOffReminder(ctx, host.KickOffRequest{RequestID: request, ConversationID: conv, ReminderID: r.ID, Revision: r.Revision, Mode: mode})
	}
	state := func(r store.Reminder) string {
		t.Helper()
		got, err := f.e.Store.Reminder(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.State
	}
	inputs := func() []store.Message {
		t.Helper()
		messages, err := f.e.Store.Messages(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		var owner []store.Message
		for _, m := range messages {
			if m.Role == "user" {
				owner = append(owner, m)
			}
		}
		return owner
	}

	// The host dies between the message and the close: the reminder is still
	// open, and the next clicks, from any device and in any mode, find that message.
	r := shown("renew the certificate")
	restore := f.refuse(t, "state.sqlite", "BEFORE UPDATE ON reminders")
	if _, err := kick("kick-lost", r, host.ModeFollowUp); err == nil {
		t.Fatal("no error")
	}
	if state(r) != store.ReminderShown {
		t.Fatal(state(r))
	}
	restore()
	var wg sync.WaitGroup
	ids := []string{"kick-a", "kick-b", "kick-a", "kick-lost"}
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = kick(id, r, []string{host.ModeFollowUp, host.ModeSteer}[i%2])
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "kick-a", "completed")
	if got := inputs(); len(got) != 1 || got[0].Text != "Let's do this: renew the certificate" || got[0].Source.Kind != "owner" || state(r) != store.ReminderDone {
		t.Fatalf("%+v %s", got, state(r))
	}
	mu.Lock()
	if len(requests) != 1 || !strings.Contains(requests[0], "the owner kicked it off with the message above") {
		t.Fatalf("%q", requests)
	}
	mu.Unlock()

	// An answer given first wins: a stale card sends nothing.
	r = shown("answered elsewhere")
	if _, err := f.h.AnswerReminder(ctx, host.ReminderRequest{RequestID: "done", Type: host.CommandReminderDone, ConversationID: conv, ReminderID: r.ID, Revision: r.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := kick("kick-stale", r, host.ModeFollowUp); !errors.Is(err, host.ErrConflict) {
		t.Fatal(err)
	}

	// A refused message leaves the reminder open; the same click works later.
	r = shown("try twice")
	refuse := f.refuse(t, "tasks.sqlite", "BEFORE INSERT ON work")
	if _, err := kick("kick-retry", r, host.ModeSteer); err == nil {
		t.Fatal("no error")
	}
	if state(r) != store.ReminderShown {
		t.Fatal("lost the reminder")
	}
	refuse()
	if _, err := kick("kick-retry", r, host.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "kick-retry", "completed")
	if got := inputs(); len(got) != 2 || state(r) != store.ReminderDone {
		t.Fatalf("%+v %s", got, state(r))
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
