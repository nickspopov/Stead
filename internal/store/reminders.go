package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Reminder states. A snooze returns a shown reminder to waiting.
const (
	ReminderWaiting   = "waiting"
	ReminderShown     = "shown"
	ReminderDone      = "done"
	ReminderCancelled = "cancelled"
)

// Reminder is a note for the owner that a conversation's agent wrote for a
// later time. It is not work: nothing here admits a run. Delivery is not part
// of the record; a channel reads the shown reminders and tells showings apart
// by Revision, which every change of state increments.
type Reminder struct {
	ID, ConversationID, Text, State string
	Revision                        int64
	// DueNS is the current due time; ShownNS the latest showing, 0 before the first.
	DueNS, ShownNS int64
}

// at_ns is the time first asked for: with the conversation and text it
// identifies a repeated create. told is 0 after a showing until an owner
// message carries it to the model.
const remindersSchema = `CREATE TABLE IF NOT EXISTS reminders (
    id TEXT PRIMARY KEY NOT NULL,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    text TEXT NOT NULL,
    at_ns INTEGER NOT NULL,
    due_ns INTEGER NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('waiting','shown','done','cancelled')),
    revision INTEGER NOT NULL DEFAULT 1,
    shown_ns INTEGER NOT NULL DEFAULT 0,
    told INTEGER NOT NULL DEFAULT 1,
    created_ns INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS reminders_create ON reminders(conversation_id,at_ns,text) WHERE state<>'cancelled';
CREATE INDEX IF NOT EXISTS reminders_due ON reminders(due_ns) WHERE state='waiting';
CREATE INDEX IF NOT EXISTS reminders_shown ON reminders(shown_ns) WHERE state='shown';`

const reminderColumns = "id,conversation_id,text,state,revision,due_ns,shown_ns"

func scanReminder(row interface{ Scan(...any) error }) (Reminder, error) {
	var r Reminder
	err := row.Scan(&r.ID, &r.ConversationID, &r.Text, &r.State, &r.Revision, &r.DueNS, &r.ShownNS)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("reminder: %w", ErrNotFound)
	}
	return r, err
}

func (s *Store) reminders(ctx context.Context, where string, args ...any) ([]Reminder, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list reminders: %w", err)
	}
	defer rows.Close()
	out := []Reminder{}
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, fmt.Errorf("list reminders: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateReminder adds a waiting reminder due at at. A repeat with the same
// conversation, text and time answers the reminder that exists, whatever
// became of it since (created false); only a cancelled one is made anew.
func (s *Store) CreateReminder(ctx context.Context, conversation, text string, at time.Time) (r Reminder, created bool, err error) {
	id, err := newID()
	if err != nil {
		return Reminder{}, false, err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	result, err := s.db.ExecContext(ctx, `INSERT INTO reminders(id,conversation_id,text,at_ns,due_ns,state,created_ns) VALUES (?,?,?,?,?,'waiting',?)
ON CONFLICT(conversation_id,at_ns,text) WHERE state<>'cancelled' DO NOTHING`, id, conversation, text, at.UnixNano(), at.UnixNano(), time.Now().UnixNano())
	if err != nil {
		return Reminder{}, false, fmt.Errorf("create reminder: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Reminder{}, false, fmt.Errorf("create reminder: %w", err)
	}
	r, err = s.reminderAt(ctx, conversation, text, at)
	return r, n == 1, err
}

func (s *Store) reminderAt(ctx context.Context, conversation, text string, at time.Time) (Reminder, error) {
	return scanReminder(s.db.QueryRowContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE conversation_id=? AND at_ns=? AND text=? AND state<>'cancelled'", conversation, at.UnixNano(), text))
}

// FindReminder returns the reminder a create with these arguments repeats.
func (s *Store) FindReminder(ctx context.Context, conversation, text string, at time.Time) (Reminder, error) {
	return s.reminderAt(ctx, conversation, text, at)
}

// Reminder returns one reminder in any state.
func (s *Store) Reminder(ctx context.Context, id string) (Reminder, error) {
	return scanReminder(s.db.QueryRowContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE id=?", id))
}

// OpenReminders lists a conversation's waiting and shown reminders, soonest first.
func (s *Store) OpenReminders(ctx context.Context, conversation string) ([]Reminder, error) {
	return s.reminders(ctx, "conversation_id=? AND state IN ('waiting','shown') ORDER BY due_ns,id", conversation)
}

// ShownReminders lists the reminders that wait for the owner, oldest showing
// first; an empty conversation means all of them.
func (s *Store) ShownReminders(ctx context.Context, conversation string) ([]Reminder, error) {
	return s.reminders(ctx, "state='shown' AND (?1='' OR conversation_id=?1) ORDER BY shown_ns,due_ns,id", conversation)
}

// ShowDueReminders moves every waiting reminder due by now to shown, in one
// statement, and returns those it moved: each due time is shown once, however
// late the host looks.
func (s *Store) ShowDueReminders(ctx context.Context, now time.Time) ([]Reminder, error) {
	var due bool
	// The poll of an idle home writes nothing.
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reminders WHERE state='waiting' AND due_ns<=?)", now.UnixNano()).Scan(&due); err != nil || !due {
		return nil, err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	return s.updateReminders(ctx, "UPDATE reminders SET state='shown',shown_ns=?1,told=0,revision=revision+1 WHERE state='waiting' AND due_ns<=?1", now.UnixNano())
}

func (s *Store) updateReminders(ctx context.Context, statement string, args ...any) ([]Reminder, error) {
	rows, err := s.db.QueryContext(ctx, statement+" RETURNING "+reminderColumns, args...)
	if err != nil {
		return nil, fmt.Errorf("update reminders: %w", err)
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, fmt.Errorf("update reminders: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinishReminder is the owner's Done on the showing the owner saw.
func (s *Store) FinishReminder(ctx context.Context, conversation, id string, revision int64) (Reminder, error) {
	return s.answerReminder(ctx, conversation, id, revision, ReminderDone, 0)
}

// SnoozeReminder is the owner's Snooze until due on the showing the owner saw.
func (s *Store) SnoozeReminder(ctx context.Context, conversation, id string, revision int64, due time.Time) (Reminder, error) {
	return s.answerReminder(ctx, conversation, id, revision, ReminderWaiting, due.UnixNano())
}

// answerReminder applies the owner's answer to the showing revision names, so
// the first of two answers wins. A repeat of the answer that won changes
// nothing; any other answer to a past showing is ErrInvalidState.
func (s *Store) answerReminder(ctx context.Context, conversation, id string, revision int64, state string, due int64) (Reminder, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	changed, err := s.updateReminders(ctx, "UPDATE reminders SET state=?1,due_ns=CASE WHEN ?2>0 THEN ?2 ELSE due_ns END,revision=revision+1 WHERE id=?3 AND conversation_id=?4 AND revision=?5 AND state='shown'", state, due, id, conversation, revision)
	if err != nil {
		return Reminder{}, err
	}
	if len(changed) == 1 {
		return changed[0], nil
	}
	r, err := s.Reminder(ctx, id)
	if err != nil {
		return Reminder{}, err
	}
	if r.ConversationID != conversation {
		return Reminder{}, fmt.Errorf("reminder: %w", ErrNotFound)
	}
	if r.Revision == revision+1 && r.State == state && (due == 0 || r.DueNS == due) {
		return r, nil
	}
	return r, fmt.Errorf("reminder is %s: %w", r.State, ErrInvalidState)
}

// CloseReminder is the agent's Done on a shown reminder, for an owner who took
// it up or dismissed it in words. One already done stays as it is; one that is
// not shown is ErrInvalidState.
func (s *Store) CloseReminder(ctx context.Context, conversation, id string) (Reminder, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	changed, err := s.updateReminders(ctx, "UPDATE reminders SET state='done',revision=revision+1 WHERE id=? AND conversation_id=? AND state='shown'", id, conversation)
	if err != nil {
		return Reminder{}, err
	}
	if len(changed) == 1 {
		return changed[0], nil
	}
	r, err := s.Reminder(ctx, id)
	switch {
	case err != nil:
		return Reminder{}, err
	case r.ConversationID != conversation:
		return Reminder{}, fmt.Errorf("reminder: %w", ErrNotFound)
	case r.State != ReminderDone:
		return r, fmt.Errorf("reminder is %s: %w", r.State, ErrInvalidState)
	}
	return r, nil
}

// CancelReminder withdraws an open reminder; a done or cancelled one stays as it is.
func (s *Store) CancelReminder(ctx context.Context, id string) (Reminder, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	changed, err := s.updateReminders(ctx, "UPDATE reminders SET state='cancelled',revision=revision+1 WHERE id=? AND state IN ('waiting','shown')", id)
	if err != nil {
		return Reminder{}, err
	}
	if len(changed) == 1 {
		return changed[0], nil
	}
	return s.Reminder(ctx, id)
}

// maxReminderNotes bounds the showings one owner message carries; the rest
// wait for the next one.
const maxReminderNotes = 10

// takeReminderNote returns the host note about reminders shown since the last
// owner message of the conversation and marks them told, in the transaction
// that stores the message: the model learns of each showing exactly once, and
// also when the owner answered it with a button first. kickedOff is the
// reminder the message itself starts, "" for any other message.
func takeReminderNote(ctx context.Context, tx *sql.Tx, conversation, kickedOff string) (string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE conversation_id=?1 AND (told=0 AND state<>'cancelled' OR id=?2) ORDER BY id<>?2,shown_ns,due_ns,id LIMIT ?3", conversation, kickedOff, maxReminderNotes)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var shown []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return "", err
		}
		shown = append(shown, r)
	}
	if err = rows.Err(); err != nil || len(shown) == 0 {
		return "", err
	}
	rows.Close()
	local := func(ns int64) string { return time.Unix(0, ns).Local().Format(time.RFC3339) }
	var note strings.Builder
	note.WriteString("[host reminder] Reminders you set here, shown to the owner; the message above may refer to one. If the owner has clearly taken up or dismissed an open one, close it with stead.reminders.done(reminder_id); otherwise leave it open:")
	for _, r := range shown {
		if _, err = tx.ExecContext(ctx, "UPDATE reminders SET told=1 WHERE id=?", r.ID); err != nil {
			return "", err
		}
		state := "still open"
		switch {
		case r.ID == kickedOff:
			state = "the owner kicked it off with the message above, which closes it"
		case r.State == ReminderDone:
			state = "the owner marked it done"
		case r.State == ReminderWaiting:
			state = "the owner snoozed it until " + local(r.DueNS)
		}
		fmt.Fprintf(&note, "\n- %s (id %s, shown %s; %s)", strconv.Quote(r.Text), r.ID, local(r.ShownNS), state)
	}
	return note.String(), nil
}
