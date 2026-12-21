package localapi

// NotificationPreview is GET /v1/profiles/{profile}/conversations/{id}/runs/{run}/notification-preview,
// served on the owner socket only, never on the web gateway. It answers for a
// completed run of an ordinary root with the run's own final (Text, nil when
// empty) and for a failed root run with Title and metadata only; a Resident
// failure is titled "Resident". Anything else is not_found: unknown
// conversation or run, a run of another conversation, a running, cancelled or
// interrupted run, a child or imported conversation, and a completed Resident
// run, whose replies are read through the Chat.
type NotificationPreview struct {
	ConversationID string       `json:"conversation_id"`
	RunID          string       `json:"run_id"`
	Status         string       `json:"status"`
	Title          string       `json:"title"`
	Origin         string       `json:"origin"`
	Resident       bool         `json:"resident"`
	Background     bool         `json:"background,omitempty"`
	Text           *BoundedText `json:"text,omitempty"`
}
