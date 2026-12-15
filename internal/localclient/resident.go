package localclient

import (
	"context"
	"errors"

	"github.com/nickspopov/stead/internal/localapi"
)

// Resident reads the profile's Resident; ok is false when it has none.
func (c *Client) Resident(ctx context.Context) (resident localapi.Resident, ok bool, err error) {
	resident, err = get[localapi.Resident](c, ctx, c.scoped("/resident"), nil)
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.Details["reason"] == localapi.ReasonNoResident {
		return localapi.Resident{}, false, nil
	}
	return resident, err == nil, err
}

// SubmitResident queues text as a follow_up turn of the Resident only while
// it is On at epoch; otherwise the daemon admits nothing (403 read_only).
func (c *Client) SubmitResident(ctx context.Context, requestID string, resident localapi.Resident, text string) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandInputSubmit, resident.ID, localapi.InputPayload{Text: text, Mode: localapi.ModeFollowUp, ResidentEpoch: resident.Epoch})
}
