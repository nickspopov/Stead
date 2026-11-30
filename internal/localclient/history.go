package localclient

import (
	"context"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// HistoryAfter reads rows newer than message id after; pass the page's
// NewestID as the next after until HasMore is false.
func (c *Client) HistoryAfter(ctx context.Context, conv string, after int64, limit int) (localapi.HistoryPage, error) {
	return get[localapi.HistoryPage](c, ctx, c.conversationPath(conv, "/history"), values("after", strconv.FormatInt(after, 10), "limit", itoa(limit)))
}
