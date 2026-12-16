package localapi

// VoiceSettings is GET and POST /v1/profiles/{p}/voice/settings. Configured
// tells whether the host has an OpenAI API key for voice, shared by every
// profile; Voice is this profile's choice from Voices.
type VoiceSettings struct {
	Configured bool     `json:"configured"`
	Voice      string   `json:"voice"`
	Voices     []string `json:"voices"`
}

// VoiceChoice is the body of POST /v1/profiles/{p}/voice/settings.
type VoiceChoice struct {
	Voice string `json:"voice"`
}

// VoiceKey is the body of POST /v1/profiles/{p}/voice/key, served on the
// owner socket only; DELETE on the same path removes the key. Both answer
// VoiceKeyState.
type VoiceKey struct {
	Key string `json:"key"`
}

type VoiceKeyState struct {
	Configured bool `json:"configured"`
}

// VoiceSDP is the answer of POST .../voice/session and of /voice/preview.
type VoiceSDP struct {
	SDP string `json:"sdp"`
}

// VoiceSessionRequest is the body of POST
// /v1/profiles/{p}/conversations/{id}/voice/session: a WebRTC offer. Epoch is
// required for the Resident, whose session starts only while it is On at
// Epoch (else 403 read_only); it must be 0 or absent elsewhere.
type VoiceSessionRequest struct {
	SDP   string `json:"sdp"`
	Epoch int64  `json:"epoch,omitempty"`
}

// VoicePreview is the body of POST /v1/profiles/{p}/voice/preview: a
// microphone-free WebRTC offer in which Voice speaks a short greeting.
type VoicePreview struct {
	Voice string `json:"voice"`
	SDP   string `json:"sdp"`
}
