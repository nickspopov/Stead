package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/store"
)

// EventReminderDue follows a reminder's change to shown. It names the
// reminder; a delivery channel reads the shown reminders for the rest.
const EventReminderDue = "reminder.due"

const (
	maxReminderRunes = 500
	maxOpenReminders = 50
)

// MaxReminderDelay bounds how far ahead a reminder may be set or snoozed.
const MaxReminderDelay = 10 * 366 * 24 * time.Hour

type reminderView struct {
	ID       string     `json:"id"`
	Text     string     `json:"text"`
	State    string     `json:"state"`
	DueAt    time.Time  `json:"due_at"`
	ShownAt  *time.Time `json:"shown_at,omitempty"`
	Existing bool       `json:"existing,omitempty"`
}

func viewReminder(r store.Reminder) reminderView {
	v := reminderView{ID: r.ID, Text: r.Text, State: r.State, DueAt: time.Unix(0, r.DueNS).UTC()}
	if r.ShownNS > 0 {
		at := time.Unix(0, r.ShownNS).UTC()
		v.ShownAt = &at
	}
	return v
}

// reminderCapability serves reminders.*. It only writes records: a reminder
// reaches the owner through the host's clock (Host.ShowDueReminders), never
// through a run.
func (e *Engine) reminderCapability(ctx context.Context, caller, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.Tasks != nil {
		if _, child, err := e.Tasks.Parent(ctx, caller); err != nil {
			return nil, err
		} else if child {
			return nil, fmt.Errorf("%s: a subagent has no reminders; tell your parent what the owner should be reminded of", method)
		}
	}
	if err := e.requireRootSessionCaller(ctx, caller); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	var a struct {
		Text string `json:"text"`
		At   string `json:"at"`
		ID   string `json:"reminder_id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&a); err != nil {
		return nil, argumentError{err}
	}
	switch method {
	case "reminders.create":
		r, existing, err := e.createReminder(ctx, caller, strings.TrimSpace(a.Text), a.At)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		view := viewReminder(r)
		view.Existing = existing
		return json.Marshal(view)
	case "reminders.list":
		open, err := e.Store.OpenReminders(ctx, caller)
		if err != nil {
			return nil, err
		}
		views := []reminderView{}
		for _, r := range open {
			views = append(views, viewReminder(r))
		}
		return json.Marshal(views)
	case "reminders.done":
		r, err := e.Store.CloseReminder(ctx, caller, a.ID)
		if errors.Is(err, store.ErrInvalidState) {
			if r.State == store.ReminderShown {
				return nil, fmt.Errorf("%s: the owner has not written since the reminder was last shown; leave it open", method)
			}
			return nil, fmt.Errorf("%s: the reminder is %s, not shown; reminders.cancel withdraws a waiting one", method, r.State)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		e.observe(Event{Kind: EventSnapshotInvalidate, ConversationID: caller, Sections: []string{"conversations"}})
		return json.Marshal(viewReminder(r))
	case "reminders.cancel":
		r, err := e.Store.Reminder(ctx, a.ID)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		// The creating root may cancel, because it may delete the conversation.
		if r.ConversationID != caller {
			if err = e.authorizeRootSessionMutation(ctx, caller, r.ConversationID, false); err != nil {
				return nil, fmt.Errorf("%s: %w", method, err)
			}
		}
		if r, err = e.cancelReminder(ctx, r.ID); err != nil {
			return nil, err
		}
		if r.State == store.ReminderStarting {
			return nil, fmt.Errorf("%s: the owner has just kicked it off", method)
		}
		return json.Marshal(viewReminder(r))
	}
	return nil, fmt.Errorf("unknown capability %q", method)
}

func (e *Engine) createReminder(ctx context.Context, conversation, text, rawAt string) (r store.Reminder, existing bool, err error) {
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > maxReminderRunes {
		return r, false, fmt.Errorf("text must be 1..%d characters", maxReminderRunes)
	}
	at, err := time.Parse(time.RFC3339, rawAt)
	if err != nil {
		return r, false, errors.New("at must be an RFC3339 time with an offset, such as 2026-01-31T09:00:00+01:00")
	}
	// A repeated call answers its reminder, also after the due time.
	if r, err = e.Store.FindReminder(ctx, conversation, text, at); err == nil {
		return r, true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return r, false, err
	}
	now := time.Now()
	if !at.After(now) {
		return r, false, fmt.Errorf("at is in the past; it is now %s", now.Format(time.RFC3339))
	}
	if at.After(now.Add(MaxReminderDelay)) {
		return r, false, errors.New("at is more than ten years ahead")
	}
	open, err := e.Store.OpenReminders(ctx, conversation)
	if err != nil {
		return r, false, err
	}
	if len(open) >= maxOpenReminders {
		return r, false, fmt.Errorf("this conversation already has %d open reminders", len(open))
	}
	r, created, err := e.Store.CreateReminder(ctx, conversation, text, at)
	if err != nil {
		return r, false, err
	}
	// A deletion that began before the insert did not see this reminder.
	if created {
		if err = e.RequireSessionAdmission(ctx, conversation); err != nil {
			_, cancelErr := e.Store.CancelReminder(context.WithoutCancel(ctx), r.ID)
			return r, false, errors.Join(err, cancelErr)
		}
	}
	return r, !created, nil
}

func (e *Engine) cancelReminder(ctx context.Context, id string) (store.Reminder, error) {
	r, err := e.Store.CancelReminder(ctx, id)
	if err == nil {
		e.observe(Event{Kind: EventSnapshotInvalidate, ConversationID: r.ConversationID, Sections: []string{"conversations"}})
	}
	return r, err
}

// refuseOpenReminders keeps a conversation whose reminders the owner has not
// seen through from being deleted: they would vanish unseen.
func (e *Engine) refuseOpenReminders(ctx context.Context, conversation string) error {
	open, err := e.Store.OpenReminders(ctx, conversation)
	if err != nil || len(open) == 0 {
		return err
	}
	var list strings.Builder
	for _, r := range open {
		fmt.Fprintf(&list, "; %s due %s: %q", r.ID, time.Unix(0, r.DueNS).Format(time.RFC3339), r.Text)
	}
	return fmt.Errorf("sessions: the conversation has %d open reminders for the owner; cancel them (reminders.cancel) before deleting it%s", len(open), list.String())
}

func init() {
	registerCapabilities(
		Capability{"reminders.create", "Remind the owner at a time, without waking you: no model runs. The conversation then shows the text under Needs you, with a desktop notification, until it is closed or snoozed. It appears in the desktop and web apps, not in Slack. Use it when the owner wants to come back to something (\"remind me tomorrow\"); use jobs.schedule when you are to do or check something then. Write the text now, for the owner, so it makes sense without this context. A repeated call with the same text and time returns the existing reminder. When the owner next writes here, a [host reminder] note tells you what was shown. Root conversations only.", map[string]string{"text": "what to remind the owner of, required, 1..500 characters, plain text", "at": "RFC3339 time with offset required, in the future; use the owner's local time zone"}},
		Capability{"reminders.list", "List this conversation's open reminders for the owner: waiting (due_at ahead), shown (not answered yet) or starting (the owner's Kick off message is on its way).", map[string]string{}},
		Capability{"reminders.done", "Close a reminder shown to the owner. Call it when the owner has clearly taken it up (\"ok, let's do it\") or dismissed it, so they need not press a button; otherwise leave it open, a message about something else is not an answer. When the owner kicked a reminder off with its button, it is closed already.", map[string]string{"reminder_id": "reminder ID required"}},
		Capability{"reminders.cancel", "Withdraw an open reminder for the owner; one already done stays done. Returns the reminder.", map[string]string{"reminder_id": "reminder ID required"}},
	)
}
