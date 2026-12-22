package localclient

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
)

// Seen reports what of conversation conv the owner was shown and returns what
// is still unseen. It is safe to repeat and to send late; an empty report only asks.
func (c *Client) Seen(ctx context.Context, conv string, report localapi.SeenReport) (localapi.SeenReply, error) {
	return post[localapi.SeenReply](c, ctx, c.conversationPath(conv, "/seen"), report)
}
