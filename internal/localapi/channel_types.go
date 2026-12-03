package localapi

import (
	"crypto/sha256"
	"encoding/hex"
)

// CommandChannelDeliver admits a message from an external program over a
// named channel as non-owner work (host.SendChannel). Its request_id must be
// ChannelRequestID(channel, id): a channel message is admitted at most once
// per agent, and a repeat returns the first receipt with duplicate set.
const CommandChannelDeliver = "channel.deliver"

// MaxChannelIDBytes bounds a channel message ID.
const MaxChannelIDBytes = 1024

// ChannelPayload is channel.deliver. Trust is "peer" or "external"; Sender
// is optional and shown label-safe.
type ChannelPayload struct {
	Channel string `json:"channel"`
	ID      string `json:"id"`
	Sender  string `json:"sender,omitempty"`
	Trust   string `json:"trust"`
	Text    string `json:"text"`
}

// ValidChannelName reports a channel name of 1..64 characters [A-Za-z0-9._-].
func ValidChannelName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ChannelRequestID is the request ID of a channel message.
func ChannelRequestID(channel, id string) string {
	sum := sha256.Sum256([]byte(id))
	return "channel:" + channel + ":" + hex.EncodeToString(sum[:16])
}
