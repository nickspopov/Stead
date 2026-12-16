package localclient

import (
	"context"
	"net/http"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
)

// AppendVoice stores frame batch seq of the transcript of voice call callID in
// conv; it answers false when that batch was already stored with the same
// frames. epoch is the call's Resident epoch for the Resident, else 0.
func (c *Client) AppendVoice(ctx context.Context, conv, callID string, seq int, frames []localapi.VoiceFrame, epoch int64) (bool, error) {
	var out localapi.VoiceAppended
	err := c.do(ctx, http.MethodPost, c.conversationPath(conv, "/voice"), nil, localapi.VoiceAppend{CallID: callID, Seq: seq, Frames: frames, Epoch: epoch}, &out)
	return out.Appended, err
}

// ResidentVoicePreview reads the conversation a voice call of the Resident
// conv started now would begin with.
func (c *Client) ResidentVoicePreview(ctx context.Context, conv string) (localapi.ResidentVoicePreview, error) {
	return get[localapi.ResidentVoicePreview](c, ctx, c.conversationPath(conv, "/voice/preview"), nil)
}

// VoiceHistory reads a page of voice calls of conv, newest first; before is 0
// or the Next of the previous page.
func (c *Client) VoiceHistory(ctx context.Context, conv string, before int64) (localapi.VoicePage, error) {
	return get[localapi.VoicePage](c, ctx, c.conversationPath(conv, "/voice"), values("before", strconv.FormatInt(before, 10)))
}
