package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// AppendVoice stores frame batch seq (0 based, in order) of the transcript of
// a voice call in a root conversation; false means the batch was already
// stored with the same frames. epoch is the call's Resident epoch for the
// Resident, else 0.
func (a *App) AppendVoice(profile, conversationID, callID string, seq int, frames []localapi.VoiceFrame, epoch int64) (Reply[bool], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (bool, error) {
		return c.AppendVoice(ctx, conversationID, callID, seq, frames, epoch)
	})
}

// VoiceHistory reads voice calls newest first; before is 0 for the first page,
// then the page's next, which is 0 at the end.
func (a *App) VoiceHistory(profile, conversationID string, before int64) (Reply[localapi.VoicePage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.VoicePage, error) {
		return c.VoiceHistory(ctx, conversationID, before)
	})
}
