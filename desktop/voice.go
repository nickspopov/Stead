package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Voice sessions, previews and settings are served by the daemon, which holds
// the OpenAI API key; these bindings only forward the page's requests.

// VoiceSettings reads whether voice has a key and the profile's voice.
func (a *App) VoiceSettings(profile string) (Reply[localapi.VoiceSettings], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.VoiceSettings, error) {
		return c.VoiceSettings(ctx)
	})
}

// SetVoice chooses the profile's voice.
func (a *App) SetVoice(profile, voice string) (Reply[localapi.VoiceSettings], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.VoiceSettings, error) {
		return c.SetVoice(ctx, voice)
	})
}

// SetVoiceKey stores the OpenAI API key every profile shares and answers
// whether a key is configured.
func (a *App) SetVoiceKey(profile, key string) (Reply[bool], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (bool, error) {
		return c.SetVoiceKey(ctx, key)
	})
}

// RemoveVoiceKey deletes the OpenAI API key and answers whether a key is
// still configured.
func (a *App) RemoveVoiceKey(profile string) (Reply[bool], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (bool, error) {
		return c.RemoveVoiceKey(ctx)
	})
}

// VoiceSession exchanges the page's WebRTC offer for the SDP answer of a
// voice session in a local root conversation.
func (a *App) VoiceSession(profile, conversationID, sdp string) (Reply[string], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (string, error) {
		return c.VoiceSession(ctx, conversationID, sdp)
	})
}

// PreviewVoice exchanges a microphone-free WebRTC offer for the SDP answer of a
// session in which voice speaks a short greeting.
func (a *App) PreviewVoice(profile, voice, sdp string) (Reply[string], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (string, error) {
		return c.PreviewVoice(ctx, voice, sdp)
	})
}
