package localclient

import (
	"context"
	"net/url"

	"github.com/nickspopov/stead/internal/localapi"
)

// NotificationPreview reads the title and, for a completed ordinary run, the
// bounded final of one finished run (localapi.NotificationPreview). It is
// served on the owner socket only.
func (c *Client) NotificationPreview(ctx context.Context, conv, runID string) (localapi.NotificationPreview, error) {
	return get[localapi.NotificationPreview](c, ctx, c.conversationPath(conv, "/runs/"+url.PathEscape(runID)+"/notification-preview"), nil)
}
