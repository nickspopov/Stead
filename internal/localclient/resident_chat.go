package localclient

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
)

// Chat reads one page of the Resident's chat, oldest item first. before is
// the previous page's NextBefore; "" reads the newest page.
func (c *Client) Chat(ctx context.Context, conv, before string, limit int) (localapi.ChatPage, error) {
	return get[localapi.ChatPage](c, ctx, c.conversationPath(conv, "/chat"), values("before", before, "limit", itoa(limit)))
}
