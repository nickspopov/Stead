package localapi

// CommandConversationPin is conversation.pin: it pins one root conversation
// after the others or unpins it, for every client.
const CommandConversationPin = "conversation.pin"

// PinPayload is conversation.pin.
type PinPayload struct {
	Pinned bool `json:"pinned"`
}

// MaxImportedPins bounds PinImport.
const MaxImportedPins = 1000

// PinImport is POST /v1/pins/import: the pins a client kept for itself before
// they were shared, in pin order. The host pins those that nobody has pinned or
// unpinned on it yet and ignores the rest, so it is safe to repeat and to send late.
type PinImport struct {
	ConversationIDs []string `json:"conversation_ids"`
}
