package localapi

import "encoding/json"

// EventBoardChanged carries BoardPayload; ConversationID is empty for global boards.
const EventBoardChanged = "board.changed"

// BoardGlobal is the {scope} path segment of the unnamed global board. A named
// global board is BoardGlobal+":"+slug; any other value is a conversation ID.
const BoardGlobal = "global"

// Board is GET /boards/{scope}: the latest revision (0 when never written) and
// the persisted UI state. Exactly one of HTML or Template is set when written.
type Board struct {
	Scope          string          `json:"scope"`
	ConversationID string          `json:"conversation_id,omitempty"`
	Title          string          `json:"title"`
	HTML           string          `json:"html,omitempty"`
	Template       string          `json:"template,omitempty"`
	Data           json.RawMessage `json:"data,omitempty"`
	Revision       int64           `json:"revision"`
	UpdatedAt      string          `json:"updated_at,omitempty"`
	State          json.RawMessage `json:"state,omitempty"`
	Name           string          `json:"name,omitempty"`
	Live           bool            `json:"live,omitempty"`
}

// BoardSummary is one entry of GET /boards, the written global boards; Scope is
// the {scope} path segment.
type BoardSummary struct {
	Scope          string `json:"scope"`
	Name           string `json:"name"`
	Title          string `json:"title"`
	ConversationID string `json:"conversation_id"`
	Revision       int64  `json:"revision"`
}

// BoardPayload.Scope is "conversation" or the {scope} path segment of a global board.
type BoardPayload struct {
	Scope string `json:"scope"`
}

// BoardStateRequest is POST /boards/{scope}/state.
type BoardStateRequest struct {
	// Revision is the board revision the state belongs to; another revision is a conflict.
	Revision int64           `json:"revision"`
	State    json.RawMessage `json:"state"`
}

// BoardActionRequest is POST /boards/{scope}/action: an owner click inside the
// board, admitted as follow_up input to the board's conversation.
type BoardActionRequest struct {
	RequestID string `json:"request_id"`
	// Revision is the board revision the owner acted on; another revision is a conflict.
	Revision int64           `json:"revision"`
	Label    string          `json:"label"`
	Payload  json.RawMessage `json:"payload"`
}
