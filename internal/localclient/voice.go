package localclient

import (
	"context"
	"net/http"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// AppendVoice stores frame batch seq of the transcript of voice call callID in
// conv; it answers false when that batch was already stored with the same
// frames.
func (c *Client) AppendVoice(ctx context.Context, conv, callID string, seq int, frames []localapi.VoiceFrame) (bool, error) {
	var out localapi.VoiceAppended
	err := c.do(ctx, http.MethodPost, c.conversationPath(conv, "/voice"), nil, localapi.VoiceAppend{CallID: callID, Seq: seq, Frames: frames}, &out)
	return out.Appended, err
}

// VoiceHistory reads a page of voice calls of conv, newest first; before is 0
// or the Next of the previous page.
func (c *Client) VoiceHistory(ctx context.Context, conv string, before int64) (localapi.VoicePage, error) {
	return get[localapi.VoicePage](c, ctx, c.conversationPath(conv, "/voice"), values("before", strconv.FormatInt(before, 10)))
}
