package localclient

import (
	"context"
	"net/url"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// Seen reports what of conversation conv the owner was shown. It is safe to
// repeat and to send late.
func (c *Client) Seen(ctx context.Context, conv string, report localapi.SeenReport) error {
	_, err := post[struct{}](c, ctx, c.conversationPath(conv, "/seen"), report)
	return err
}

// ItemSeen asks whether the owner has seen the local reply with the given
// message ID or action seq, or, with neither, the outcome of run.
func (c *Client) ItemSeen(ctx context.Context, conv, run string, messageID, actionSeq int64) (bool, error) {
	item, err := get[localapi.SeenItem](c, ctx, c.conversationPath(conv, "/seen"), url.Values{
		"run": {run}, "message_id": {strconv.FormatInt(messageID, 10)}, "action_seq": {strconv.FormatInt(actionSeq, 10)}})
	return item.Seen, err
}
