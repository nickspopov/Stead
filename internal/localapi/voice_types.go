package localapi

// VoiceAppend is POST /v1/profiles/{p}/conversations/{id}/voice: frame batch
// Seq (0 based, in order) of the transcript of voice call CallID in a root
// conversation. The daemon stamps the call's start; the transcript is never
// model context. A repeated batch with the same frames answers Appended
// false; other frames at a stored Seq, a gap, or a call stored as text
// answers 409 conflict. Epoch is the Resident epoch of the call: the
// Resident admits frames only while On at Epoch (else 403 read_only); other
// conversations refuse a nonzero Epoch.
type VoiceAppend struct {
	CallID string       `json:"call_id"`
	Seq    int          `json:"seq"`
	Frames []VoiceFrame `json:"frames"`
	Epoch  int64        `json:"epoch,omitempty"`
}

// VoiceFrame is one utterance with Text by speaker "owner" or "assistant",
// or for speaker "delegation" the moment the owner's request RequestID went
// to the agent. Times are integer
// milliseconds from the start of the call.
type VoiceFrame struct {
	Speaker   string `json:"speaker"`
	StartMS   int64  `json:"start_ms"`
	EndMS     int64  `json:"end_ms"`
	Text      string `json:"text,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type VoiceAppended struct {
	Appended bool `json:"appended"`
}

// VoicePage is GET /v1/profiles/{p}/conversations/{id}/voice?before=N: calls
// newest first. before=0 reads from the newest call; Next is the before of
// the following page, 0 at the end. A page may hold fewer calls than the
// maximum when its transcripts are long.
type VoicePage struct {
	Calls []VoiceCall `json:"calls"`
	Next  int64       `json:"next"`
}

// VoiceCall carries Frames, or for a call stored before frames existed its
// plain Text.
type VoiceCall struct {
	ID        string       `json:"id"`
	StartedAt string       `json:"started_at"` // RFC 3339, UTC
	Text      string       `json:"text,omitempty"`
	Frames    []VoiceFrame `json:"frames,omitempty"`
}

// ResidentVoicePreview is GET /v1/profiles/{p}/conversations/{id}/voice/preview
// for the Resident in any mode: the conversation a Resident voice call started
// now would begin with, oldest first; Messages is len(Input) and Bytes the
// UTF-8 bytes of their text. The next call's instructions are
// ResidentSettingsView.VoiceCallInstructions.
type ResidentVoicePreview struct {
	Input    []VoiceTurn `json:"input"`
	Messages int         `json:"messages"`
	Bytes    int         `json:"bytes"`
}

// VoiceTurn is one message of ResidentVoicePreview: Role user or assistant.
type VoiceTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}
