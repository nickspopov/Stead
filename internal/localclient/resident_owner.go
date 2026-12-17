package localclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// The owner's Resident controls (capability resident.manage) and inspection
// (resident.inspection).

func post[T any](c *Client, ctx context.Context, path string, body any) (T, error) {
	var out T
	err := c.do(ctx, http.MethodPost, path, nil, body, &out)
	return out, err
}

// ResidentCreate runs resident.create; the settled receipt's ConversationID is
// the Resident. Retry a lost response with the same request ID.
func (c *Client) ResidentCreate(ctx context.Context, requestID string, payload localapi.ResidentCreatePayload) (localapi.Receipt, error) {
	return c.command(ctx, requestID, localapi.CommandResidentCreate, "", payload)
}

// ResidentMode turns the Resident On or Off. After a lost response read
// Resident again instead of repeating the request.
func (c *Client) ResidentMode(ctx context.Context, request localapi.ResidentModeRequest) (localapi.Resident, error) {
	return post[localapi.Resident](c, ctx, c.scoped("/resident/mode"), request)
}

// ResidentSettings reads the settings, or the defaults with mode "absent"
// before a Resident exists.
func (c *Client) ResidentSettings(ctx context.Context) (localapi.ResidentSettingsView, error) {
	return get[localapi.ResidentSettingsView](c, ctx, c.scoped("/resident/settings"), nil)
}

// ResidentDefaults reads the defaults a new Resident on provider and model
// starts with, fitted to that model's window; only while there is no Resident.
func (c *Client) ResidentDefaults(ctx context.Context, provider, model string) (localapi.ResidentSettingsView, error) {
	return get[localapi.ResidentSettingsView](c, ctx, c.scoped("/resident/settings"), url.Values{"provider": {provider}, "model": {model}})
}

// ResidentSave writes the full settings at the revision read, or with Preview
// renders them without writing.
func (c *Client) ResidentSave(ctx context.Context, request localapi.ResidentSettingsRequest) (localapi.ResidentSettingsView, error) {
	return post[localapi.ResidentSettingsView](c, ctx, c.scoped("/resident/settings"), request)
}

// ResidentHeartbeat schedules a heartbeat job; the request's RequestID makes
// a retry return the same job.
func (c *Client) ResidentHeartbeat(ctx context.Context, request localapi.ResidentHeartbeatRequest) (localapi.ResidentHeartbeatReply, error) {
	return post[localapi.ResidentHeartbeatReply](c, ctx, c.scoped("/resident/heartbeat"), request)
}

// ResidentInspection reads the overview, or with runsBefore or foldsBefore (a
// previous page's NextBefore; 0 omits it) one older page of that section.
func (c *Client) ResidentInspection(ctx context.Context, runsBefore, foldsBefore int64) (localapi.ResidentInspection, error) {
	cursor := func(n int64) string {
		if n == 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	return get[localapi.ResidentInspection](c, ctx, c.scoped("/resident/inspection"), values("runs_before", cursor(runsBefore), "folds_before", cursor(foldsBefore)))
}
