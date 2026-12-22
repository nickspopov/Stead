package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func reminderStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	// A database from before reminders gains the table on open.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(`CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL); INSERT INTO conversations(id) VALUES ('c'),('other')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path, "c"
}

func mustRemind(t *testing.T, s *Store, conversation, text string, at time.Time) Reminder {
	t.Helper()
	r, created, err := s.CreateReminder(context.Background(), conversation, text, at)
	if err != nil || !created {
		t.Fatalf("create %q = %+v, %v, %v", text, r, created, err)
	}
	return r
}

func show(t *testing.T, s *Store, now time.Time) []Reminder {
	t.Helper()
	due, err := s.ShowDueReminders(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func TestReminderIsShownOnceHoweverLate(t *testing.T) {
	ctx := context.Background()
	s, path, c := reminderStore(t)
	at := time.Now().Add(time.Hour)
	r := mustRemind(t, s, c, "call back", at)
	if again, created, err := s.CreateReminder(ctx, c, "call back", at.In(time.FixedZone("x", 3600))); err != nil || created || again.ID != r.ID {
		t.Fatalf("repeated create = %+v, %v, %v", again, created, err)
	}
	if due := show(t, s, at.Add(-time.Nanosecond)); len(due) != 0 {
		t.Fatal(due)
	}
	// The host was off for days, then restarts and looks twice; then the clock is set back.
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	late := at.Add(72 * time.Hour)
	if due := show(t, s, late); len(due) != 1 || due[0].ID != r.ID || due[0].State != ReminderShown || due[0].ShownNS != late.UnixNano() || due[0].DueNS != at.UnixNano() {
		t.Fatalf("due = %+v", due)
	}
	if due := append(show(t, s, late), show(t, s, at.Add(-time.Hour))...); len(due) != 0 {
		t.Fatalf("shown again: %+v", due)
	}
	shown, err := s.ShownReminders(ctx, c)
	if err != nil || len(shown) != 1 {
		t.Fatal(shown, err)
	}
	if elsewhere, err := s.ShownReminders(ctx, "other"); err != nil || len(elsewhere) != 0 {
		t.Fatal(elsewhere, err)
	}

	// Snooze returns it to waiting; the next showing is a new one.
	next := late.Add(time.Hour)
	first := shown[0]
	snoozed, err := s.SnoozeReminder(ctx, c, r.ID, first.Revision, next, nil)
	if err != nil || snoozed.State != ReminderWaiting || snoozed.DueNS != next.UnixNano() {
		t.Fatal(snoozed, err)
	}
	if _, err = s.SnoozeReminder(ctx, c, r.ID, first.Revision, next, nil); err != nil {
		t.Fatal("a repeated answer failed:", err)
	}
	if _, err = s.FinishReminder(ctx, c, r.ID, first.Revision, nil); !errors.Is(err, ErrInvalidState) {
		t.Fatal("a late Done undid the snooze:", err)
	}
	second := show(t, s, next)
	if len(second) != 1 || second[0].Revision <= snoozed.Revision {
		t.Fatal(second)
	}
	if _, err = s.FinishReminder(ctx, c, r.ID, first.Revision, nil); !errors.Is(err, ErrInvalidState) {
		t.Fatal("a stale Done finished a later showing:", err)
	}
	if _, err = s.FinishReminder(ctx, "other", r.ID, second[0].Revision, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if done, err := s.FinishReminder(ctx, c, r.ID, second[0].Revision, nil); err != nil || done.State != ReminderDone {
		t.Fatal(done, err)
	}
	// Done is final for every later look, repeat and cancel.
	if due := show(t, s, next.Add(time.Hour)); len(due) != 0 {
		t.Fatal(due)
	}
	if again, created, err := s.CreateReminder(ctx, c, "call back", at); err != nil || created || again.State != ReminderDone {
		t.Fatal(again, created, err)
	}
	if after, err := s.CancelReminder(ctx, r.ID); err != nil || after.State != ReminderDone {
		t.Fatal(after, err)
	}
}

func TestReminderAnswersRace(t *testing.T) {
	ctx := context.Background()
	s, _, c := reminderStore(t)
	now := time.Now()
	for i := range 20 {
		r := mustRemind(t, s, c, strings.Repeat("x", i+1), now)
		rev := show(t, s, now)[0].Revision
		var wg sync.WaitGroup
		results := make([]error, 3)
		wg.Add(5)
		go func() { defer wg.Done(); _, results[0] = s.FinishReminder(ctx, c, r.ID, rev, nil) }()
		go func() { defer wg.Done(); _, results[1] = s.SnoozeReminder(ctx, c, r.ID, rev, now.Add(time.Hour), nil) }()
		go func() { defer wg.Done(); _, results[2] = s.KickOffReminder(ctx, c, r.ID, rev, nil) }()
		go func() { defer wg.Done(); _, _ = s.CancelReminder(ctx, r.ID) }()
		go func() { defer wg.Done(); _, _ = s.ShowDueReminders(ctx, now) }()
		wg.Wait()
		won := 0
		for _, err := range results {
			if err == nil {
				won++
			}
		}
		if won > 1 {
			t.Fatal("two answers won")
		}
		got, err := s.Reminder(ctx, r.ID)
		if err != nil || got.State == ReminderShown {
			t.Fatal(got, err)
		}
		if _, err = s.ReopenReminder(ctx, got); err != nil {
			t.Fatal(err)
		}
		if _, err = s.CancelReminder(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnerMessageCarriesEachShowingOnce(t *testing.T) {
	ctx := context.Background()
	s, _, c := reminderStore(t)
	now := time.Now()
	owner := func(text string) string {
		t.Helper()
		run, id, err := s.StartRunMessage(ctx, c, Message{Role: "user", Text: text, Source: Source{Kind: "owner", Via: "local"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.FinishRun(ctx, run, "completed", nil); err != nil {
			t.Fatal(err)
		}
		messages, err := s.Messages(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		last := messages[len(messages)-1]
		if last.ID != id || last.Text != text {
			t.Fatalf("owner text changed: %+v", last)
		}
		return last.Source.ReminderNote
	}
	open := mustRemind(t, s, c, "still \"open\"", now)
	done := mustRemind(t, s, c, "finished one", now)
	withdrawn := mustRemind(t, s, c, "withdrawn", now)
	mustRemind(t, s, c, "later", now.Add(time.Hour))
	mustRemind(t, s, "other", "not here", now)
	if note := owner("before"); note != "" {
		t.Fatal(note)
	}
	show(t, s, now)
	if _, err := s.FinishReminder(ctx, c, done.ID, 2, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelReminder(ctx, withdrawn.ID); err != nil {
		t.Fatal(err)
	}
	// Input that is not the owner's does not take the note.
	if err := s.Append(ctx, c, Message{Role: "user", Text: "event", Source: Source{Kind: "job"}}); err != nil {
		t.Fatal(err)
	}
	note := owner("ok, let's do it")
	for _, want := range []string{"[host reminder]", `"still \"open\""`, open.ID, "still open", `"finished one"`, "marked it done"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note lacks %q: %s", want, note)
		}
	}
	for _, not := range []string{"later", "withdrawn", "not here"} {
		if strings.Contains(note, not) {
			t.Fatalf("note has %q: %s", not, note)
		}
	}
	if note = owner("again"); note != "" {
		t.Fatal("told twice:", note)
	}
	messages, err := s.Messages(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	last := messages[len(messages)-1].ID
	if page, err := s.RecallRead(ctx, c, last, 0, 5, 0, 0, 1<<16); err != nil || len(page.Messages) == 0 {
		t.Fatal(page, err)
	} else {
		for _, m := range page.Messages {
			if m.Source != nil && m.Source.ReminderNote != "" {
				t.Fatal("recall shows the host note:", m.Source.ReminderNote)
			}
		}
	}
	// An owner message after the showing is what lets the agent close it.
	if _, err := s.SnoozeReminder(ctx, c, open.ID, 2, now.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	show(t, s, now.Add(time.Minute))
	if r, err := s.CloseReminder(ctx, c, open.ID); !errors.Is(err, ErrInvalidState) || r.State != ReminderShown {
		t.Fatal("closed a showing no owner message followed:", r, err)
	}
	if note = owner("third"); !strings.Contains(note, open.ID) || strings.Contains(note, done.ID) {
		t.Fatal("a new showing was not told:", note)
	}
	if r, err := s.CloseReminder(ctx, c, open.ID); err != nil || r.State != ReminderDone {
		t.Fatal(r, err)
	}
}
