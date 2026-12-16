package localclient

import (
	"context"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
)

// VoiceSettings reads whether voice has a key and this profile's voice.
func (c *Client) VoiceSettings(ctx context.Context) (localapi.VoiceSettings, error) {
	return get[localapi.VoiceSettings](c, ctx, c.scoped("/voice/settings"), nil)
}

// SetVoice chooses this profile's voice, one of VoiceSettings.Voices.
func (c *Client) SetVoice(ctx context.Context, voice string) (localapi.VoiceSettings, error) {
	var out localapi.VoiceSettings
	err := c.do(ctx, http.MethodPost, c.scoped("/voice/settings"), nil, localapi.VoiceChoice{Voice: voice}, &out)
	return out, err
}

// SetVoiceKey stores the OpenAI API key shared by every profile; the owner
// socket serves it, the web gateway does not.
func (c *Client) SetVoiceKey(ctx context.Context, key string) (bool, error) {
	var out localapi.VoiceKeyState
	err := c.do(ctx, http.MethodPost, c.scoped("/voice/key"), nil, localapi.VoiceKey{Key: key}, &out)
	return out.Configured, err
}

// RemoveVoiceKey deletes the OpenAI API key for voice.
func (c *Client) RemoveVoiceKey(ctx context.Context) (bool, error) {
	var out localapi.VoiceKeyState
	err := c.do(ctx, http.MethodDelete, c.scoped("/voice/key"), nil, nil, &out)
	return out.Configured, err
}

// VoiceSession exchanges the WebRTC offer sdp for the answer of a voice
// session in the local root conversation conv; epoch is the Resident's epoch
// for a Resident call, else 0.
func (c *Client) VoiceSession(ctx context.Context, conv, sdp string, epoch int64) (string, error) {
	var out localapi.VoiceSDP
	err := c.do(ctx, http.MethodPost, c.conversationPath(conv, "/voice/session"), nil, localapi.VoiceSessionRequest{SDP: sdp, Epoch: epoch}, &out)
	return out.SDP, err
}

// PreviewVoice exchanges a microphone-free WebRTC offer for the answer of a
// session in which voice speaks a short greeting.
func (c *Client) PreviewVoice(ctx context.Context, voice, sdp string) (string, error) {
	var out localapi.VoiceSDP
	err := c.do(ctx, http.MethodPost, c.scoped("/voice/preview"), nil, localapi.VoicePreview{Voice: voice, SDP: sdp}, &out)
	return out.SDP, err
}
