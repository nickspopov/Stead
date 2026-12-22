package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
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

// CheckReminders marks the reminders due by now as shown and tells clients, and
// reopens those whose Kick off message was lost. It writes records and events
// only and admits no work, so no model runs.
func (h *Host) CheckReminders(ctx context.Context, now time.Time) error {
	due, err := h.Store.ShowDueReminders(ctx, now)
	for _, r := range due {
		h.emit(r.ConversationID, "conversations")
		if h.Engine.Observer != nil {
			h.Engine.Observer.Observe(engine.Event{Kind: engine.EventReminderDue, ConversationID: r.ConversationID, ReminderID: r.ID, At: time.Now().UTC()})
		}
	}
	return errors.Join(err, h.settleKickOffs(ctx))
}

// ReminderRequest answers the showing Revision of a reminder. Until is the
// new due time of a snooze and zero for done.
type ReminderRequest struct {
	RequestID, Type, ConversationID, ReminderID string
	Revision                                    int64
	Until                                       time.Time
}

// AnswerReminder is the owner's Done or Snooze. It touches the record only, so
// it also works while the Resident is Off. The receipt commits with the answer.
func (h *Host) AnswerReminder(ctx context.Context, req ReminderRequest) (Receipt, error) {
	sum := digest(req.Type, req.ConversationID, req.ReminderID, strconv.FormatInt(req.Revision, 10), req.Until.UTC().Format(time.RFC3339Nano))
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
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: req.Type, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	states, err := storedReceipt(receipt)
	if err != nil {
		return Receipt{}, err
	}
	durable := context.WithoutCancel(ctx)
	switch req.Type {
	case CommandReminderDone:
		_, err = h.Store.FinishReminder(durable, req.ConversationID, req.ReminderID, req.Revision, states)
	case CommandReminderSnooze:
		now := time.Now()
		if !req.Until.After(now) || req.Until.After(now.Add(engine.MaxReminderDelay)) {
			return Receipt{}, fmt.Errorf("%w: until must be a future time within ten years", ErrInvalid)
		}
		_, err = h.Store.SnoozeReminder(durable, req.ConversationID, req.ReminderID, req.Revision, req.Until, states)
	default:
		return Receipt{}, fmt.Errorf("%w: unknown reminder command %q", ErrInvalid, req.Type)
	}
	if err != nil {
		return Receipt{}, reminderError(err)
	}
	h.emit(req.ConversationID, "conversations")
	return receipt, nil
}

func storedReceipt(r Receipt) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(r)
	return map[string]json.RawMessage{requestKey(r.RequestID): raw}, err
}

func reminderError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: reminder", ErrNotFound)
	case errors.Is(err, store.ErrInvalidState):
		return fmt.Errorf("%w: the reminder was already answered or withdrawn", ErrConflict)
	}
	return err
}

// kickOffPrefix opens the owner message a kicked off reminder becomes.
const kickOffPrefix = "Let's do this: "

// kickOffKey is the task key of a showing's Kick off message. The "local:"
// part makes it local owner input; no client request ID contains a slash.
func kickOffKey(r store.Reminder) string {
	return fmt.Sprintf("local:kick/%s/%d", r.ID, r.Kicked)
}

// KickOffRequest tells the agent to start on the showing Revision of a
// reminder. Mode is the mode Send would use now, ResidentEpoch the epoch the
// owner sees (0 for an ordinary conversation).
type KickOffRequest struct {
	RequestID, ConversationID, ReminderID, Mode string
	Revision, ResidentEpoch                     int64
}

// KickOffReminder submits the reminder's text as an ordinary owner message. It
// is the only reminder path that starts a run. The showing is reserved first,
// so no other answer gets between; its message is admitted under a key made of
// the showing, so any number of clicks on any number of devices admits one;
// and only storing that message closes the reminder. When the message is
// refused here, or lost later (settleKickOffs), the reminder is shown again.
// The record and the task queue hold the whole state: the receipt is written
// once the message is admitted, and before that a retry finds the truth there.
func (h *Host) KickOffReminder(ctx context.Context, req KickOffRequest) (Receipt, error) {
	if req.Mode != ModeFollowUp && req.Mode != ModeSteer {
		return Receipt{}, fmt.Errorf("%w: mode must be follow_up or steer", ErrInvalid)
	}
	if h.Tasks == nil {
		return Receipt{}, fmt.Errorf("%w: task service unavailable", ErrUnsupported)
	}
	sum := digest(CommandReminderKickOff, req.ConversationID, req.ReminderID, strconv.FormatInt(req.Revision, 10), req.Mode, strconv.FormatInt(req.ResidentEpoch, 10))
	h.mu.Lock()
	defer h.mu.Unlock()
	prior, err := h.prior(ctx, req.RequestID, CommandReminderKickOff, sum)
	if err != nil {
		return Receipt{}, err
	}
	if prior != nil {
		prior.Duplicate = true
		return h.live(ctx, *prior)
	}
	receipt := Receipt{RequestID: req.RequestID, Type: CommandReminderKickOff, ConversationID: req.ConversationID, Status: ReceiptAccepted, Digest: sum, CreatedAt: time.Now().UTC()}
	durable := context.WithoutCancel(ctx)
	accept := func(a tasks.Admission) (Receipt, error) {
		h.emit(req.ConversationID, "conversations", "snapshot")
		receipt.CommandID, receipt.WorkID, receipt.WorkStatus = a.ID, a.ID, a.Status
		// Without its receipt the command is not acknowledged: a retry of the
		// same request finds the message and answers the same command.
		if err := h.writeReceipt(durable, receipt); err != nil {
			return Receipt{}, fmt.Errorf("%w: %v", ErrUnknown, err)
		}
		return receipt, nil
	}
	r, err := h.Store.Reminder(ctx, req.ReminderID)
	if err != nil {
		return Receipt{}, reminderError(err)
	}
	if r.ConversationID != req.ConversationID {
		return Receipt{}, reminderError(store.ErrNotFound)
	}
	// This showing was kicked off before: its message is on its way or
	// stored, or it was lost and the reminder is shown anew.
	if r.Kicked == req.Revision {
		a, alive, err := h.settleKickOff(durable, r)
		if err != nil {
			return Receipt{}, err
		}
		if !alive {
			return Receipt{}, reminderError(store.ErrInvalidState)
		}
		receipt.Duplicate = true
		return accept(a)
	}
	origin, err := h.requireRoot(ctx, req.ConversationID)
	if err != nil {
		return Receipt{}, err
	}
	if epoch, err := h.Engine.ResidentEpoch(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	} else if epoch != req.ResidentEpoch {
		return Receipt{}, engine.ErrResidentOff
	}
	receipt.Mode = req.Mode
	if origin == OriginSlack {
		receipt.Mode = ModeFollowUp // as in admit
	}
	if r, err = h.Store.KickOffReminder(durable, req.ConversationID, req.ReminderID, req.Revision); err != nil {
		return Receipt{}, reminderError(err)
	}
	source := store.Source{Kind: "owner", Via: "local", ReminderID: r.ID}
	a, err := h.Tasks.EnqueueWithMode(input.WithResidentEpoch(durable, req.ResidentEpoch), req.ConversationID, kickOffKey(r), kickOffPrefix+r.Text, receipt.Mode, source)
	if err != nil {
		// Whether the message was admitted is decided only by reading it back;
		// if that fails too, the next check decides.
		found, alive, settleErr := h.settleKickOff(durable, r)
		if settleErr != nil {
			return Receipt{}, fmt.Errorf("%w: %v", ErrUnknown, errors.Join(err, settleErr))
		}
		if !alive {
			return Receipt{}, err
		}
		a = found
	}
	return accept(a)
}

// settleKickOffs reopens reminders whose Kick off message will never be
// stored: the host died before admitting it, or its work ended first (stopped,
// cancelled in the queue, a Resident turned Off, a crash).
func (h *Host) settleKickOffs(ctx context.Context) error {
	if h.Tasks == nil {
		return nil
	}
	starting, err := h.Store.StartingReminders(ctx)
	if err != nil || len(starting) == 0 {
		return err
	}
	// Under the lock no reservation is between its record and its admission.
	h.mu.Lock()
	defer h.mu.Unlock()
	if starting, err = h.Store.StartingReminders(ctx); err != nil {
		return err
	}
	for _, r := range starting {
		_, _, settleErr := h.settleKickOff(ctx, r)
		err = errors.Join(err, settleErr)
	}
	return err
}

// settleKickOff returns the work of a kicked off reminder's message; alive is
// false when there is none or it ended without storing the message, and then
// the reminder is shown again. The caller holds h.mu.
func (h *Host) settleKickOff(ctx context.Context, r store.Reminder) (a tasks.Admission, alive bool, err error) {
	a, admitted, err := h.Tasks.AdmissionByKey(ctx, r.ConversationID, kickOffKey(r))
	if err != nil {
		return a, false, err
	}
	if admitted {
		switch a.Status {
		case "completed", "failed", "cancelled", "interrupted", "skipped":
		default:
			return a, true, nil // still on its way
		}
	}
	// Storing the message closes the reminder in the same transaction, so one
	// still starting after its work ended has no message.
	reopened, err := h.Store.ReopenReminder(ctx, r)
	if err != nil {
		return a, false, err
	}
	if reopened {
		h.emit(r.ConversationID, "conversations")
	}
	return a, admitted && !reopened, nil
}
