package host

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/store"
)

const (
	CommandReminderDone    = "reminder.done"
	CommandReminderSnooze  = "reminder.snooze"
	CommandReminderKickOff = "reminder.kick_off"
)

// ReminderPoll is how often the daemon looks for due reminders. A poll of the
// wall clock, not a timer to the due time, also finds what became due while
// the machine slept or its clock was set.
const ReminderPoll = 5 * time.Second

// ShowDueReminders marks the reminders due by now as shown and tells clients.
// It writes records and events only and admits no work, so no model runs.
// Another delivery channel would be called here, for each reminder returned.
func (h *Host) ShowDueReminders(ctx context.Context, now time.Time) error {
	due, err := h.Store.ShowDueReminders(ctx, now)
	for _, r := range due {
		h.emit(r.ConversationID, "conversations")
		if h.Engine.Observer != nil {
			h.Engine.Observer.Observe(engine.Event{Kind: engine.EventReminderDue, ConversationID: r.ConversationID, ReminderID: r.ID, At: time.Now().UTC()})
		}
	}
	return err
}

// ReminderRequest answers the showing Revision of a reminder. Until is the
// new due time of a snooze and zero for done.
type ReminderRequest struct {
	RequestID, Type, ConversationID, ReminderID string
	Revision                                    int64
	Until                                       time.Time
}

// AnswerReminder is the owner's Done or Snooze. It touches the record only, so
// it also works while the Resident is Off.
func (h *Host) AnswerReminder(ctx context.Context, req ReminderRequest) (Receipt, error) {
	sum := digest(req.Type, req.ConversationID, req.ReminderID, strconv.FormatInt(req.Revision, 10), req.Until.UTC().Format(time.RFC3339Nano))
	h.reminderMu.Lock()
	defer h.reminderMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, req.Type, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	durable := context.WithoutCancel(ctx)
	switch req.Type {
	case CommandReminderDone:
		_, err = h.Store.FinishReminder(durable, req.ConversationID, req.ReminderID, req.Revision)
	case CommandReminderSnooze:
		now := time.Now()
		if !req.Until.After(now) || req.Until.After(now.Add(engine.MaxReminderDelay)) {
			return Receipt{}, fmt.Errorf("%w: until must be a future time within ten years", ErrInvalid)
		}
		_, err = h.Store.SnoozeReminder(durable, req.ConversationID, req.ReminderID, req.Revision, req.Until)
	default:
		return Receipt{}, fmt.Errorf("%w: unknown reminder command %q", ErrInvalid, req.Type)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Receipt{}, fmt.Errorf("%w: reminder", ErrNotFound)
	case errors.Is(err, store.ErrInvalidState):
		return Receipt{}, fmt.Errorf("%w: the reminder was already answered or withdrawn", ErrConflict)
	case err != nil:
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: req.Type, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	h.emit(req.ConversationID, "conversations")
	// The answer is idempotent for its showing: a lost receipt write is
	// repaired by a same-ID retry.
	if err = h.writeReceipt(durable, receipt); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// kickOffPrefix opens the owner message a kicked off reminder becomes.
const kickOffPrefix = "Let's do this: "

// KickOffRequest tells the agent to start on the showing Revision of a
// reminder. Mode is the mode Send would use now.
type KickOffRequest struct {
	RequestID, ConversationID, ReminderID, Mode string
	Revision                                    int64
}

// KickOffReminder submits the reminder's text as an ordinary owner message and
// closes the reminder. The message is admitted under an ID made of the showing,
// so any number of clicks on any number of devices admits one; the reminder is
// closed only after the admission, so a failed one leaves it open. It is the
// only reminder path that starts a run.
func (h *Host) KickOffReminder(ctx context.Context, req KickOffRequest) (Receipt, error) {
	if req.Mode != ModeFollowUp && req.Mode != ModeSteer {
		return Receipt{}, fmt.Errorf("%w: mode must be follow_up or steer", ErrInvalid)
	}
	revision := strconv.FormatInt(req.Revision, 10)
	sum := digest(CommandReminderKickOff, req.ConversationID, req.ReminderID, revision)
	h.reminderMu.Lock()
	defer h.reminderMu.Unlock()
	h.mu.Lock()
	r, err := h.prior(ctx, req.RequestID, CommandReminderKickOff, sum)
	h.mu.Unlock()
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return h.live(ctx, *r)
	}
	reminder, err := h.Store.Reminder(ctx, req.ReminderID)
	if errors.Is(err, store.ErrNotFound) || err == nil && reminder.ConversationID != req.ConversationID {
		return Receipt{}, fmt.Errorf("%w: reminder", ErrNotFound)
	}
	if err != nil {
		return Receipt{}, err
	}
	inputID := "reminder-" + req.ReminderID + "-" + revision
	input, err := h.Receipt(ctx, inputID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Receipt{}, err
	}
	if err != nil || input.WorkID == "" {
		if reminder.State != store.ReminderShown || reminder.Revision != req.Revision {
			return Receipt{}, fmt.Errorf("%w: the reminder was already answered or withdrawn", ErrConflict)
		}
		epoch, err := h.Engine.ResidentEpoch(ctx, req.ConversationID)
		if err != nil {
			return Receipt{}, err
		}
		first := Receipt{RequestID: inputID, Type: CommandInput, ConversationID: req.ConversationID, Mode: req.Mode, Digest: digest(CommandInput, req.ConversationID, inputID)}
		source := store.Source{Kind: "owner", Via: "local", RequestID: inputID, ReminderID: req.ReminderID}
		if input, err = h.admit(ctx, first, kickOffPrefix+reminder.Text, nil, source, epoch); err != nil {
			return Receipt{}, err
		}
		if input.WorkID == "" {
			return Receipt{}, ErrUnknown
		}
	}
	durable := context.WithoutCancel(ctx)
	// The agent may have closed it meanwhile; the message is admitted either way.
	if _, err = h.Store.FinishReminder(durable, req.ConversationID, req.ReminderID, req.Revision); err != nil && !errors.Is(err, store.ErrInvalidState) {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "conversations")
	receipt := input
	receipt.RequestID, receipt.Type, receipt.Digest, receipt.Duplicate, receipt.CreatedAt = req.RequestID, CommandReminderKickOff, sum, false, time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err = h.writeReceipt(durable, receipt); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}
