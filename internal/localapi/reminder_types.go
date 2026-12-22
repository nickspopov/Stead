package localapi

import "time"

// Reminder commands: the owner's answer to a shown reminder. The payload
// revision names the showing the owner saw; when another client answered it
// first, the command fails with conflict and changes nothing.
const (
	CommandReminderDone   = "reminder.done"
	CommandReminderSnooze = "reminder.snooze"
	// CommandReminderKickOff submits the reminder's text as an owner message
	// which closes the reminder once it is stored; one showing admits one
	// message however often it is sent, and a lost one shows the reminder again. The receipt names that message's work.
	CommandReminderKickOff = "reminder.kick_off"
)

// EventReminderDue: a reminder became due and is shown (ReminderDuePayload).
// No run belongs to it.
const EventReminderDue = "reminder.due"

// ReminderDuePayload is reminder.due. Read the text with GET /v1/reminders.
type ReminderDuePayload struct {
	ReminderID string `json:"reminder_id"`
}

// Reminder is a due reminder waiting for the owner's answer: a note
// the conversation's agent wrote for the owner. Text is untrusted plain text.
type Reminder struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	DueAt    time.Time `json:"due_at"`
	ShownAt  time.Time `json:"shown_at"`
	Revision int64     `json:"revision"`
}

// ShownReminder is one entry of ReminderList; Title names its conversation.
type ShownReminder struct {
	Reminder
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
}

// ReminderList is GET /v1/reminders: every shown reminder of the profile,
// oldest showing first. Showings differ by ID and Revision.
type ReminderList struct {
	Reminders []ShownReminder `json:"reminders"`
}

// ReminderDonePayload is reminder.done.
type ReminderDonePayload struct {
	ReminderID string `json:"reminder_id"`
	Revision   int64  `json:"revision"`
}

// ReminderSnoozePayload is reminder.snooze; Until is the new due time.
type ReminderSnoozePayload struct {
	ReminderID string    `json:"reminder_id"`
	Revision   int64     `json:"revision"`
	Until      time.Time `json:"until"`
}

// ReminderKickOffPayload is reminder.kick_off; Mode is InputPayload.Mode.
type ReminderKickOffPayload struct {
	ReminderID string `json:"reminder_id"`
	Revision   int64  `json:"revision"`
	Mode       string `json:"mode"`
	// ResidentEpoch is the epoch the client shows, required in the Resident.
	ResidentEpoch int64 `json:"resident_epoch,omitempty"`
}
