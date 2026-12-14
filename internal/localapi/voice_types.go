package localapi

// VoiceAppend is POST /v1/profiles/{p}/conversations/{id}/voice: chunk Seq
// (0 based, in order) of the plain-text transcript of voice call CallID in a
// root conversation. The daemon stamps the time; the transcript is never
// model context. A repeated chunk with the same text answers Appended false;
// other text at a stored Seq, or a gap, answers 409 conflict.
type VoiceAppend struct {
	CallID string `json:"call_id"`
	Seq    int    `json:"seq"`
	Text   string `json:"text"`
}

type VoiceAppended struct {
	Appended bool `json:"appended"`
}

// VoicePage is GET /v1/profiles/{p}/conversations/{id}/voice?before=N: calls
// newest first, each with its chunks joined in Seq order. before=0 reads from
// the newest call; Next is the before of the following page, 0 at the end.
type VoicePage struct {
	Calls []VoiceCall `json:"calls"`
	Next  int64       `json:"next"`
}

type VoiceCall struct {
	ID        string `json:"id"`
	StartedAt string `json:"started_at"` // RFC 3339, UTC
	Text      string `json:"text"`
}
