package localapi

import "encoding/json"

// EventBoardChanged carries BoardPayload; ConversationID is empty for global boards.
const (
	EventBoardChanged = "board.changed"
	// EventBoardState carries BoardPayload when a board's UI state changes; older clients ignore it.
	EventBoardState = "board.state"
)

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
	// Files is the board's file access {request?, grant?}, each {id, folder, mode, reason, at}
	// with mode "read" or "read-write" and media: true if pictures, video and audio are
	// included; a refused request has refused: true.
	Files json.RawMessage `json:"files,omitempty"`
}

// BoardSummary is one entry of GET /boards, the written global boards; Scope is
// the {scope} path segment.
type BoardSummary struct {
	Scope          string `json:"scope"`
	Name           string `json:"name"`
	Title          string `json:"title"`
	ConversationID string `json:"conversation_id"`
	Revision       int64  `json:"revision"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	Pinned         int64  `json:"pinned,omitempty"`
}

// BoardPinRequest is POST /boards/{scope}/pin.
type BoardPinRequest struct {
	Pinned bool `json:"pinned"`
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

// BoardAccessRequest is POST /boards/{scope}/access: the owner's answer to a
// file access request, or the end of a grant.
type BoardAccessRequest struct {
	// ID is the id of the request (allow, refuse) or grant (revoke) the owner
	// was shown; a conflict means it has changed.
	ID string `json:"id"`
	// Action is allow, allow-media (for a request with media: true, so that a page
	// which does not show media cannot allow it), refuse or revoke.
	Action string `json:"action"`
}

// BoardFilesRequest is POST /boards/{scope}/files: one SteadBoard.files call.
// Its error codes are those of internal/boardfiles.
type BoardFilesRequest struct {
	// Revision and Grant are the board revision and the grant id the calling document was shown with.
	Revision int64  `json:"revision"`
	Grant    string `json:"grant"`
	// Op is list, read, search, write, create, rename or remove.
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

// BoardMediaHeader is the response header of GET /boards/{scope}/media, the JSON
// {type, size, version} of the file whose piece the body is. The route's own
// Content-Type never lets a file run as a document.
const BoardMediaHeader = "Stead-Media"

// BoardActionRequest is POST /boards/{scope}/action: an owner click inside the
// board, admitted as follow_up input to the board's conversation.
type BoardActionRequest struct {
	RequestID string `json:"request_id"`
	// Revision is the board revision the owner acted on; another revision is a conflict.
	Revision int64           `json:"revision"`
	Label    string          `json:"label"`
	Payload  json.RawMessage `json:"payload"`
}
