package phonegateway

import (
	"bytes"
	"encoding/json"
	"regexp"
)

// Body limits, those of the local API or lower.
const (
	smallBody      = 16 << 10
	jsonBody       = 256 << 10
	boardStateBody = 256<<10 + 16<<10
	attachmentBody = 5 << 20
)

// route is one allowed method and path; a {segment} stands for one non-empty
// path segment. Without a limit the body must be empty. check may refuse or
// rewrite the body. A route with an answer never reaches the API.
type route struct {
	method string
	path   string
	limit  int64
	check  func([]byte) ([]byte, error)
	answer string
}

// noVoice is a localapi.VoiceSettings without a key: the phone offers no calls.
const noVoice = `{"configured":false,"voice":"marin","voices":["marin"]}`

const (
	profilePath      = "/v1/profiles/{profile}"
	conversationPath = profilePath + "/conversations/{id}"
	boardPath        = profilePath + "/boards/{scope}"
)

// routes is all that a phone can reach. It can read and talk to every agent of
// the host. What changes the host itself is missing on purpose: agents, models,
// instructions, sign-in, folders, the Resident switch and the pairing.
var routes = []route{
	{method: "GET", path: "/v1/info"},
	{method: "GET", path: "/v1/profiles"},
	{method: "GET", path: "/v1/events"},

	{method: "GET", path: profilePath + "/conversations"},
	{method: "GET", path: profilePath + "/search"},
	{method: "GET", path: profilePath + "/work"},
	{method: "GET", path: profilePath + "/shells"},
	{method: "GET", path: profilePath + "/jobs"},
	{method: "GET", path: profilePath + "/jobs/{job}/occurrences"},
	{method: "GET", path: profilePath + "/artifacts/{artifact}"},
	{method: "GET", path: profilePath + "/resident"},
	{method: "POST", path: profilePath + "/commands", limit: jsonBody, check: checkCommand},
	{method: "GET", path: profilePath + "/commands/{request}"},

	{method: "GET", path: conversationPath + "/snapshot"},
	{method: "GET", path: conversationPath + "/history"},
	{method: "GET", path: conversationPath + "/chat"},
	{method: "GET", path: conversationPath + "/work"},
	{method: "GET", path: conversationPath + "/shells"},
	{method: "GET", path: conversationPath + "/shells/{shell}/tail"},
	{method: "POST", path: conversationPath + "/seen", limit: smallBody},
	{method: "GET", path: conversationPath + "/messages/{message}/content"},
	{method: "GET", path: conversationPath + "/messages/{message}/attachments/{index}"},
	{method: "POST", path: conversationPath + "/attachments", limit: attachmentBody},
	{method: "GET", path: conversationPath + "/attachments/{attachment}"},
	{method: "DELETE", path: conversationPath + "/attachments/{attachment}"},

	{method: "GET", path: profilePath + "/boards"},
	{method: "GET", path: boardPath},
	{method: "GET", path: boardPath + "/data"},
	{method: "POST", path: boardPath + "/pin", limit: smallBody},
	{method: "POST", path: boardPath + "/state", limit: boardStateBody},
	{method: "POST", path: boardPath + "/action", limit: jsonBody},
	{method: "POST", path: boardPath + "/access", limit: smallBody, check: checkBoardAccess},
	{method: "POST", path: boardPath + "/files", limit: smallBody, check: checkBoardFiles},

	{method: "GET", path: profilePath + "/memory/tree"},
	{method: "GET", path: profilePath + "/memory/file"},
	{method: "GET", path: profilePath + "/memory/stats"},
	{method: "GET", path: profilePath + "/memory/search"},
	{method: "GET", path: profilePath + "/memory/history"},
	{method: "GET", path: profilePath + "/memory/version"},

	{method: "GET", path: profilePath + "/voice/settings", answer: noVoice},
	// Refused with a reason of their own, so that the app can say why.
	{method: "POST", path: profilePath + "/voice/preview", limit: jsonBody, check: refuseVoice},
	{method: "GET", path: conversationPath + "/voice", check: refuseVoice},
	{method: "POST", path: conversationPath + "/voice", limit: jsonBody, check: refuseVoice},
	{method: "GET", path: conversationPath + "/voice/preview", check: refuseVoice},
	{method: "POST", path: conversationPath + "/voice/session", limit: jsonBody, check: refuseVoice},
}

func refuseVoice([]byte) ([]byte, error) { return nil, errVoice }

var allowedCommands = map[string]bool{
	"conversation.create": true, "conversation.stop": true, "conversation.rename": true, "conversation.pin": true, "conversation.background": true,
	"input.submit": true, "queue.cancel": true, "agent.cancel": true,
	"job.pause": true, "job.resume": true, "job.cancel": true,
	"reminder.done": true, "reminder.snooze": true, "reminder.kick_off": true,
	"goal.edit": true, "goal.pause": true, "goal.resume": true, "goal.clear": true, "goal.close": true,
}

var requestID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// checkCommand returns the command encoded anew, so that the API reads exactly
// the type that was checked even when the body repeats a key.
func checkCommand(body []byte) ([]byte, error) {
	var command struct {
		RequestID      string          `json:"request_id"`
		Type           string          `json:"type"`
		ConversationID string          `json:"conversation_id,omitempty"`
		Payload        json.RawMessage `json:"payload"`
	}
	if parse(body, &command) != nil {
		return nil, errBadRequest
	}
	if !allowedCommands[command.Type] {
		return nil, errCommand
	}
	if !requestID.MatchString(command.RequestID) || !bytes.HasPrefix(command.Payload, []byte("{")) {
		return nil, errBadRequest
	}
	if command.Type == "conversation.create" {
		var create struct {
			Name        string   `json:"name"`
			Provider    string   `json:"provider,omitempty"`
			Model       string   `json:"model,omitempty"`
			Thinking    string   `json:"thinking,omitempty"`
			Background  bool     `json:"background,omitempty"`
			CWD         string   `json:"cwd,omitempty"`
			NativeTools []string `json:"native_tools,omitempty"`
		}
		if parse(command.Payload, &create) != nil {
			return nil, errBadRequest
		}
		if create.CWD != "" || len(create.NativeTools) > 0 {
			return nil, errLocalOnly
		}
		if create.Provider != "" || create.Model != "" {
			return nil, errModel
		}
		command.Payload = compact(create)
	}
	return compact(command), nil
}

// checkBoardAccess lets the phone only take back a board's access to a folder.
func checkBoardAccess(body []byte) ([]byte, error) {
	var answer struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if parse(body, &answer) != nil {
		return nil, errBadRequest
	}
	if answer.Action != "revoke" {
		return nil, errLocalOnly
	}
	return compact(answer), nil
}

// checkBoardFiles lets a board on the phone read a granted folder, not change it.
func checkBoardFiles(body []byte) ([]byte, error) {
	var call struct {
		Revision int64           `json:"revision"`
		Grant    string          `json:"grant"`
		Op       string          `json:"op"`
		Args     json.RawMessage `json:"args"`
	}
	if parse(body, &call) != nil {
		return nil, errBadRequest
	}
	if call.Op != "list" && call.Op != "read" && call.Op != "search" {
		return nil, errLocalOnly
	}
	return compact(call), nil
}
