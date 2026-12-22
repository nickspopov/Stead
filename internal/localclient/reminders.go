package localclient

import (
	"context"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// Reminders lists the due reminders that wait for the owner.
func (c *Client) Reminders(ctx context.Context) (localapi.ReminderList, error) {
	return get[localapi.ReminderList](c, ctx, c.scoped("/reminders"), nil)
}

// ReminderDone finishes the showing revision of a reminder.
func (c *Client) ReminderDone(ctx context.Context, requestID, conv, reminder string, revision int64) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandReminderDone, conv, localapi.ReminderDonePayload{ReminderID: reminder, Revision: revision})
}

// ReminderKickOff submits a reminder's text as an owner message, which closes
// it; epoch is the Resident's, else 0.
func (c *Client) ReminderKickOff(ctx context.Context, requestID, conv, reminder string, revision int64, mode string, epoch int64) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandReminderKickOff, conv, localapi.ReminderKickOffPayload{ReminderID: reminder, Revision: revision, Mode: mode, ResidentEpoch: epoch})
}

// ReminderSnooze shows a reminder again at until.
func (c *Client) ReminderSnooze(ctx context.Context, requestID, conv, reminder string, revision int64, until time.Time) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandReminderSnooze, conv, localapi.ReminderSnoozePayload{ReminderID: reminder, Revision: revision, Until: until})
}
