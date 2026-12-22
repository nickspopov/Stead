package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Reminder states. A snooze returns a shown reminder to waiting. Starting is
// a shown reminder whose Kick off message is on its way to history: storing
// that message makes it done, and losing the message makes it shown again.
const (
	ReminderWaiting   = "waiting"
	ReminderShown     = "shown"
	ReminderStarting  = "starting"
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
	// Kicked is the revision of the showing kicked off, 0 when none is or its message was lost.
	Kicked int64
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
    state TEXT NOT NULL CHECK(state IN ('waiting','shown','starting','done','cancelled')),
    revision INTEGER NOT NULL DEFAULT 1,
    shown_ns INTEGER NOT NULL DEFAULT 0,
    told INTEGER NOT NULL DEFAULT 1,
    kicked INTEGER NOT NULL DEFAULT 0,
    created_ns INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS reminders_create ON reminders(conversation_id,at_ns,text) WHERE state<>'cancelled';
CREATE INDEX IF NOT EXISTS reminders_due ON reminders(due_ns) WHERE state='waiting';
CREATE INDEX IF NOT EXISTS reminders_shown ON reminders(shown_ns) WHERE state='shown';`

const reminderColumns = "id,conversation_id,text,state,revision,due_ns,shown_ns,kicked"

func scanReminder(row interface{ Scan(...any) error }) (Reminder, error) {
	var r Reminder
	err := row.Scan(&r.ID, &r.ConversationID, &r.Text, &r.State, &r.Revision, &r.DueNS, &r.ShownNS, &r.Kicked)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("reminder: %w", ErrNotFound)
	}
	return r, err
}

// queryReminders reads the reminders a SELECT or an UPDATE … RETURNING yields.
func queryReminders(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, statement string, args ...any) ([]Reminder, error) {
	rows, err := q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("reminders: %w", err)
	}
	defer rows.Close()
	out := []Reminder{}
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, fmt.Errorf("reminders: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) reminders(ctx context.Context, where string, args ...any) ([]Reminder, error) {
	return queryReminders(ctx, s.db, "SELECT "+reminderColumns+" FROM reminders WHERE "+where, args...)
}

// FindReminder returns the reminder a create with these arguments repeats: the
// one with this conversation, text and first due time that was not cancelled,
// whatever became of it since.
func (s *Store) FindReminder(ctx context.Context, conversation, text string, at time.Time) (Reminder, error) {
	return scanReminder(s.db.QueryRowContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE conversation_id=? AND at_ns=? AND text=? AND state<>'cancelled'", conversation, at.UnixNano(), text))
}

// CreateReminder adds a waiting reminder due at at, or answers the one it
// repeats (created false).
func (s *Store) CreateReminder(ctx context.Context, conversation, text string, at time.Time) (r Reminder, created bool, err error) {
	id, err := newID()
	if err != nil {
		return Reminder{}, false, err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	made, err := queryReminders(ctx, s.db, `INSERT INTO reminders(id,conversation_id,text,at_ns,due_ns,state,created_ns) VALUES (?,?,?,?,?,'waiting',?)
ON CONFLICT(conversation_id,at_ns,text) WHERE state<>'cancelled' DO NOTHING RETURNING `+reminderColumns, id, conversation, text, at.UnixNano(), at.UnixNano(), time.Now().UnixNano())
	if err != nil {
		return Reminder{}, false, err
	}
	if len(made) == 1 {
		return made[0], true, nil
	}
	r, err = s.FindReminder(ctx, conversation, text, at)
	return r, false, err
}

// Reminder returns one reminder in any state.
func (s *Store) Reminder(ctx context.Context, id string) (Reminder, error) {
	return scanReminder(s.db.QueryRowContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE id=?", id))
}

// OpenReminders lists a conversation's reminders that are not closed, soonest first.
func (s *Store) OpenReminders(ctx context.Context, conversation string) ([]Reminder, error) {
	return s.reminders(ctx, "conversation_id=? AND state IN ('waiting','shown','starting') ORDER BY due_ns,id", conversation)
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
	return queryReminders(ctx, s.db, statement+" RETURNING "+reminderColumns, args...)
}

// An answer names the showing it is for by revision, so the first of two
// answers wins and any later one to that showing is ErrInvalidState; only a
// repeat of the answer that won is accepted and changes nothing. states, the
// command receipt, are written with the answer.

// FinishReminder is the owner's Done.
func (s *Store) FinishReminder(ctx context.Context, conversation, id string, revision int64, states map[string]json.RawMessage) (Reminder, error) {
	return s.answerReminder(ctx, conversation, id, revision, states, "state='done'", func(r Reminder) bool {
		return r.State == ReminderDone && r.Revision == revision+1
	})
}

// SnoozeReminder is the owner's Snooze until due.
func (s *Store) SnoozeReminder(ctx context.Context, conversation, id string, revision int64, due time.Time, states map[string]json.RawMessage) (Reminder, error) {
	return s.answerReminder(ctx, conversation, id, revision, states, "state='waiting',due_ns="+strconv.FormatInt(due.UnixNano(), 10), func(r Reminder) bool {
		return r.State == ReminderWaiting && r.Revision == revision+1 && r.DueNS == due.UnixNano()
	})
}

// KickOffReminder reserves a showing for its Kick off message: from here on no
// other answer is accepted. The message closes the reminder when it is stored
// (takeReminderNote); if it is lost, ReopenReminder shows the reminder again.
func (s *Store) KickOffReminder(ctx context.Context, conversation, id string, revision int64) (Reminder, error) {
	return s.answerReminder(ctx, conversation, id, revision, nil, "state='starting',kicked=revision", func(r Reminder) bool {
		return r.Kicked == revision && (r.State == ReminderStarting || r.State == ReminderDone)
	})
}

func (s *Store) answerReminder(ctx context.Context, conversation, id string, revision int64, states map[string]json.RawMessage, set string, repeats func(Reminder) bool) (Reminder, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Reminder{}, fmt.Errorf("answer reminder: %w", err)
	}
	defer tx.Rollback()
	changed, err := queryReminders(ctx, tx, "UPDATE reminders SET "+set+",revision=revision+1 WHERE id=? AND conversation_id=? AND revision=? AND state='shown' RETURNING "+reminderColumns, id, conversation, revision)
	if err != nil {
		return Reminder{}, err
	}
	var r Reminder
	if len(changed) == 1 {
		r = changed[0]
	} else if r, err = scanReminder(tx.QueryRowContext(ctx, "SELECT "+reminderColumns+" FROM reminders WHERE id=? AND conversation_id=?", id, conversation)); err != nil {
		return Reminder{}, err
	} else if !repeats(r) {
		return r, fmt.Errorf("reminder is %s: %w", r.State, ErrInvalidState)
	}
	if err = putStatesTx(ctx, tx, states); err != nil {
		return Reminder{}, err
	}
	if err = tx.Commit(); err != nil {
		return Reminder{}, fmt.Errorf("answer reminder: %w", err)
	}
	return r, nil
}

// StartingReminders lists the reminders whose Kick off message is not stored yet.
func (s *Store) StartingReminders(ctx context.Context) ([]Reminder, error) {
	return s.reminders(ctx, "state='starting' ORDER BY id")
}

// ReopenReminder shows a starting reminder again, at its place, as a new
// revision; reopened is false when its message was stored meanwhile.
func (s *Store) ReopenReminder(ctx context.Context, r Reminder) (reopened bool, err error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	changed, err := s.updateReminders(ctx, "UPDATE reminders SET state='shown',kicked=0,revision=revision+1 WHERE id=? AND revision=? AND state='starting'", r.ID, r.Revision)
	return len(changed) == 1, err
}

// CloseReminder is the agent's Done, for an owner who took a shown reminder up
// or dismissed it in words. It needs an owner message stored after the latest
// showing (told): without one, also after a snooze, there is no answer to act
// on. One already done stays as it is.
func (s *Store) CloseReminder(ctx context.Context, conversation, id string) (Reminder, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	changed, err := s.updateReminders(ctx, "UPDATE reminders SET state='done',revision=revision+1 WHERE id=? AND conversation_id=? AND state='shown' AND told=1", id, conversation)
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

// CancelReminder withdraws a waiting or shown reminder; in any other state it
// stays as it is.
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

// longNote is the number of reminders above which their texts are clipped.
const longNote = 10

// takeReminderNote runs in the transaction that stores an owner message. It
// closes the reminder the message kicks off (kickedOff, else "") and returns
// the host note that goes with the message: the kicked off reminder and those
// shown since the last owner message, which are then marked told. The model
// learns of a showing once, also when a button answered it first; a reminder
// shown twice between two messages is told as it stands.
func takeReminderNote(ctx context.Context, tx *sql.Tx, conversation, kickedOff string) (string, error) {
	var note []string
	if kickedOff != "" {
		closed, err := queryReminders(ctx, tx, "UPDATE reminders SET state='done',told=1,revision=revision+1 WHERE id=? AND conversation_id=? AND state='starting' RETURNING "+reminderColumns, kickedOff, conversation)
		if err != nil {
			return "", err
		}
		for _, r := range closed {
			note = append(note, fmt.Sprintf("[host reminder] The owner sent the message above with Kick off on the reminder you set (id %s). It is closed.", r.ID))
		}
	}
	shown, err := queryReminders(ctx, tx, "UPDATE reminders SET told=1 WHERE conversation_id=? AND told=0 AND state<>'cancelled' RETURNING "+reminderColumns, conversation)
	if err != nil || len(shown) == 0 {
		return strings.Join(note, "\n"), err
	}
	slices.SortFunc(shown, func(a, b Reminder) int {
		return cmp.Or(cmp.Compare(a.ShownNS, b.ShownNS), cmp.Compare(a.DueNS, b.DueNS), strings.Compare(a.ID, b.ID))
	})
	local := func(ns int64) string { return time.Unix(0, ns).Local().Format(time.RFC3339) }
	note = append(note, "[host reminder] Reminders you set here, shown to the owner; the message above may refer to one. If the owner has clearly taken up or dismissed an open one, close it with stead.reminders.done(reminder_id); otherwise leave it open:")
	for _, r := range shown {
		state := "still open"
		switch r.State {
		case ReminderDone:
			state = "the owner marked it done"
		case ReminderStarting:
			state = "the owner kicked it off; that message is still queued"
		case ReminderWaiting:
			state = "the owner snoozed it until " + local(r.DueNS)
		}
		text := r.Text
		if len(shown) > longNote {
			text = Excerpt(text, 120)
		}
		note = append(note, fmt.Sprintf("- %s (id %s, shown %s; %s)", strconv.Quote(text), r.ID, local(r.ShownNS), state))
	}
	return strings.Join(note, "\n"), nil
}
