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

// ChatAround reads the window of the Resident's chat around the item with
// Chat key key; localapi.ReasonNotInChat when it has no such item.
func (c *Client) ChatAround(ctx context.Context, conv, key string, limit int) (localapi.ChatPage, error) {
	return get[localapi.ChatPage](c, ctx, c.conversationPath(conv, "/chat"), values("around", key, "limit", itoa(limit)))
}

// ChatAfter reads the items of the Resident's chat after a page's NextAfter.
func (c *Client) ChatAfter(ctx context.Context, conv, after string, limit int) (localapi.ChatPage, error) {
	return get[localapi.ChatPage](c, ctx, c.conversationPath(conv, "/chat"), values("after", after, "limit", itoa(limit)))
}
