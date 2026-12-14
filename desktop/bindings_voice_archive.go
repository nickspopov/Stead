package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// AppendVoice stores chunk seq (0 based, in order) of the plain-text
// transcript of a voice call in a root conversation; false means the chunk was
// already stored with the same text.
func (a *App) AppendVoice(profile, conversationID, callID string, seq int, text string) (Reply[bool], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (bool, error) {
		return c.AppendVoice(ctx, conversationID, callID, seq, text)
	})
}

// VoiceHistory reads voice calls newest first; before is 0 for the first page,
// then the page's next, which is 0 at the end.
func (a *App) VoiceHistory(profile, conversationID string, before int64) (Reply[localapi.VoicePage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.VoicePage, error) {
		return c.VoiceHistory(ctx, conversationID, before)
	})
}
