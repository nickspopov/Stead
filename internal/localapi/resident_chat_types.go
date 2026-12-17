package localapi

import "time"

// EventResidentReply is resident.reply: the Resident selected a final for an
// input or recorded an explicit action (ResidentReplyPayload).
const EventResidentReply = "resident.reply"

// ReasonNotResident is Error.Details["reason"] when a Resident-only read
// names another conversation.
const ReasonNotResident = "not_resident"

// ReasonNotInChat is Error.Details["reason"] when a Chat read around= names
// no Chat item of the conversation.
const ReasonNotInChat = "not_in_chat"

// ReasonInvalidReplyTo is Error.Details["reason"] when InputPayload.ReplyTo
// names no agent message of the Resident's Chat.
const ReasonInvalidReplyTo = "invalid_reply_to"

// ConversationResident is Conversation.Resident, set only on the profile's
// Resident. LocalReply moves only when a reply for the local audience is
// committed; a client raises unread for the Resident only when it grows.
type ConversationResident struct {
	Mode       string    `json:"mode"`
	Epoch      int64     `json:"epoch"`
	LocalReply ReplyMark `json:"local_reply"`
}

// ReplyMark is the durable local-reply watermark: the newest final row
// selected for a local input and the newest local action seq, 0 for none.
// It grows when either part grows.
type ReplyMark struct {
	MessageID int64 `json:"message_id"`
	ActionSeq int64 `json:"action_seq"`
}

// Chat item kinds and audiences.
const (
	ChatInput    = "input"
	ChatFinal    = "final"
	ChatMessage  = "message"
	ChatReaction = "reaction"

	AudienceLocal = "local"
	AudienceSlack = "slack"
)

// ChatPage is GET /v1/profiles/{profile}/conversations/{id}/chat?before=&limit=
// for the Resident: direct inputs, finals selected for an input, and explicit
// actions, oldest first. Pass NextBefore as the next before= for older items.
// around=<key> instead reads the window around the item with that key, about
// half before it (404 with reason not_in_chat when the conversation has no
// such item), and after=<cursor> the items after a NextAfter cursor; both set
// HasNewer and NextAfter (the newest item read) and never mark replies read.
type ChatPage struct {
	ConversationID string     `json:"conversation_id"`
	Items          []ChatItem `json:"items"`
	HasMore        bool       `json:"has_more"`
	NextBefore     string     `json:"next_before,omitempty"`
	HasNewer       bool       `json:"has_newer"`
	NextAfter      string     `json:"next_after,omitempty"`
	LocalReply     ReplyMark  `json:"local_reply"`
}

// ChatItem is one Chat entry. Key is stable: m:<message id> for an input,
// f:<message id> for a final, a:<seq> for an action. Slack items belong to
// the journal lane and never raise unread. Outcome is set on inputs only:
// running, failed, cancelled, interrupted, replied, silent or unsent (a
// final was written but not selected; its text is never returned). Delivery
// is the transport state of a Slack item, set by the receipt hook.
// Attachments of an input or final are numbered as Row.Attachments. Emoji is
// the character of a reaction to a standard emoji, empty for a custom one.
// Quote is the item a final or message answers, or the agent message an
// input replies to. Artifacts are the published images and videos a message
// shows, in order.
type ChatItem struct {
	Key             string       `json:"key"`
	Kind            string       `json:"kind"`
	Audience        string       `json:"audience"`
	RunID           string       `json:"run_id"`
	MessageID       int64        `json:"message_id,omitempty"`
	ActionSeq       int64        `json:"action_seq,omitempty"`
	ActionID        string       `json:"action_id,omitempty"`
	TargetMessageID int64        `json:"target_message_id,omitempty"`
	Text            *BoundedText `json:"text,omitempty"`
	Source          *Source      `json:"source,omitempty"`
	Outcome         string       `json:"outcome,omitempty"`
	Delivery        string       `json:"delivery,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	Emoji           string       `json:"emoji,omitempty"`
	Quote           *ChatQuote   `json:"quote,omitempty"`
	Artifacts       []Artifact   `json:"artifacts,omitempty"`
	CreatedAt       *time.Time   `json:"created_at,omitempty"`
	// InputKey is the target input's key of a Slack final or action, for
	// the receipt hook only; it is never serialized.
	InputKey string `json:"-"`
}

// ChatQuote is ChatItem.Quote and Row.Quote: Key of the quoted item, Author owner, peer
// (a Slack peer's input) or agent, and its Chat text on one line, at most 200 characters with "…" when
// cut (empty for an attachment-only input). Missing marks a target that no
// longer resolves.
type ChatQuote struct {
	Key     string `json:"key"`
	Author  string `json:"author"`
	Text    string `json:"text"`
	Missing bool   `json:"missing,omitempty"`
}

// ResidentReplyPayload is resident.reply. MessageID is set for a final,
// ActionSeq and ActionID for an action, TargetMessageID when it answers an
// input.
type ResidentReplyPayload struct {
	RunID           string `json:"run_id"`
	Kind            string `json:"kind"`
	Audience        string `json:"audience"`
	MessageID       int64  `json:"message_id,omitempty"`
	ActionSeq       int64  `json:"action_seq,omitempty"`
	ActionID        string `json:"action_id,omitempty"`
	TargetMessageID int64  `json:"target_message_id,omitempty"`
}
