package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Boards are Stead's owner-facing HTML surfaces: one global board and one per
// root conversation. Each is a single SQLite state row holding the latest
// revision; the persisted UI state (SteadBoard.state) is a separate row so a
// board.write keeps it.

const (
	// MaxBoardBytes bounds the JSON-encoded board.write arguments, so a board
	// plus its state always fits kernel.MaxBoardHostBytes on board.read.
	MaxBoardBytes      = 1 << 20
	MaxBoardStateBytes = 256 << 10
	EventBoardChanged  = "board.changed"
	BoardScopeGlobal   = "global"
	boardScopeConv     = "conversation"
	boardActionGap     = time.Second
	boardActionBurst   = 10
	// MaxBoardActionBytes is the input bound of the local API (128 KiB), header included.
	MaxBoardActionBytes = 128 << 10
)

func init() {
	scope := "optional conversation (default; a subagent reads its root conversation's board) or global"
	registerCapabilities(
		Capability{"board.write", "Replace a board shown to the owner beside the chat (desktop Board tab, a narrow strip; global: Board page) with your own HTML document (sandboxed, inline CSS/JS only, no network) or a template with data; never blocks. Recipes: todo for checklists, actions for a yes/no confirmation, options for choosing a direction, questionnaire for several open questions. Inside the board, window.SteadBoard offers templates.{todo,actions,options,questionnaire,kanban,table,chart}(el, data), state.get()/set(obj) persisted per board, and send(payload, {label}) which arrives later as a [board action: label] input. Forwarded only after an owner click or key in the board (sends within the next few seconds also pass); at most one action per second and 10 per minute. Keeps the persisted state unless reset_state (always reset for actions and options). Arguments at most 1 MiB encoded. Root conversations only (any origin; the owner answers in the desktop app; from Slack, say in the thread that the board is waiting); returns {scope, revision}.", map[string]string{"html": "complete HTML document or fragment, or use template", "template": "todo, actions, options, questionnaire, kanban, table or chart, or use html", "data": "template data object (see board.templates)", "title": "optional board title", "scope": scope, "reset_state": "optional bool, default false: clear the persisted SteadBoard.state"}},
		Capability{"board.read", "Read a board: title, html or template+data, revision, updated_at and the owner's persisted SteadBoard.state (ticked todos, moved cards, draft answers).", map[string]string{"scope": scope}},
		Capability{"board.clear", "Clear a board and its persisted state (root conversations only).", map[string]string{"scope": scope}},
		Capability{"board.templates", "Data shapes of the board templates (plain text everywhere): todo {groups:[{title,items:[{id,text,done,note}]}]}; actions {prompt,context,buttons:[{id,label,style:primary|secondary|danger}]} sends {choice:id} labelled with the button label, then shows the choice and disables the buttons; options {prompt,context,items:[{id,title,text,recommended:bool}],free_text:bool (default true: one optional note)} sends {choice:id,note} labelled with the item title, recommended items first; questionnaire {submit_label, topics:[{title,questions:[{id,prompt,context,options:[str],recommended:str,free_text:bool}]}]} sends {answers:{id:value}}; kanban {columns:[{id,title,cards:[{id,title,text}]}]} (stacked collapsible columns in the narrow strip); table {columns:[str],rows:[[cell]]}; chart {kind:bar|line,labels:[str],series:[{name,values:[num]}]}. State keys used: todo {done:{itemId:bool}}, actions {choice}, options {choice,note}, questionnaire {answers}, kanban {columns:{cardId:columnId},collapsed:{columnId:bool}}.", map[string]string{}},
	)
}

var boardTemplates = map[string]bool{"todo": true, "actions": true, "options": true, "questionnaire": true, "kanban": true, "table": true, "chart": true}

// Board is the stored board; ConversationID is the board's conversation, or for
// the global board the conversation that wrote it last (board actions go there).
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
}

func boardKey(conversation string) string {
	if conversation == "" {
		return "board/global"
	}
	return "board/conversation/" + conversation
}

// ReadBoard returns the board of a conversation, or the global board for "".
// A board never written has revision 0.
func (e *Engine) ReadBoard(ctx context.Context, conversation string) (Board, error) {
	board := Board{Scope: boardScopeConv, ConversationID: conversation}
	if conversation == "" {
		board.Scope = BoardScopeGlobal
	}
	raw, err := e.Store.GetState(ctx, boardKey(conversation))
	if err != nil || raw == nil {
		return board, err
	}
	if err := json.Unmarshal(raw, &board); err != nil {
		return board, err
	}
	board.State, err = e.Store.GetState(ctx, boardKey(conversation)+"/state")
	return board, err
}

// SetBoardState replaces the persisted UI state of the board at revision.
func (e *Engine) SetBoardState(ctx context.Context, conversation string, revision int64, state json.RawMessage) error {
	if len(state) > MaxBoardStateBytes {
		return fmt.Errorf("%w: state exceeds %d bytes", ErrBoardInvalid, MaxBoardStateBytes)
	}
	var object map[string]any
	if err := json.Unmarshal(state, &object); err != nil || object == nil {
		return fmt.Errorf("%w: state must be a JSON object", ErrBoardInvalid)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	if _, err := e.currentBoard(ctx, conversation, revision); err != nil {
		return err
	}
	return e.Store.PutState(ctx, boardKey(conversation)+"/state", state)
}

// currentBoard returns the board when it has content at exactly revision.
func (e *Engine) currentBoard(ctx context.Context, conversation string, revision int64) (Board, error) {
	board, err := e.ReadBoard(ctx, conversation)
	switch {
	case err != nil:
		return board, err
	case board.Revision == 0 || board.HTML == "" && board.Template == "":
		return board, ErrBoardNotFound
	case board.Revision != revision:
		return board, fmt.Errorf("%w: shown revision %d, current %d", ErrBoardConflict, revision, board.Revision)
	}
	return board, nil
}

// boardLabel keeps a label to one printable line without the brackets of host labels.
func boardLabel(label string) string {
	label = strings.Map(func(r rune) rune {
		if r == '[' || r == ']' || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, label)
	return strings.Join(strings.Fields(label), " ")
}

// BoardAction formats an owner action on the board at revision as input to the
// conversation that wrote that revision. It reserves a rate slot (one per
// second and boardActionBurst per minute per board); call release when the input
// was not admitted.
func (e *Engine) BoardAction(ctx context.Context, conversation string, revision int64, label string, payload json.RawMessage) (target, text string, release func(), err error) {
	label = boardLabel(label)
	if label == "" || len(label) > 200 {
		return "", "", nil, fmt.Errorf("%w: label must be 1..200 bytes of text", ErrBoardInvalid)
	}
	compact, err := json.Marshal(payload)
	if err != nil || len(payload) == 0 {
		return "", "", nil, fmt.Errorf("%w: payload must be JSON", ErrBoardInvalid)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, err := e.currentBoard(ctx, conversation, revision)
	if err != nil {
		return "", "", nil, err
	}
	text = fmt.Sprintf("[board action: %s] (%s board %q, revision %d)\n%s", label, board.Scope, board.Title, board.Revision, compact)
	if len(text) > MaxBoardActionBytes {
		return "", "", nil, fmt.Errorf("%w: action exceeds %d bytes", ErrBoardInvalid, MaxBoardActionBytes)
	}
	key := boardKey(conversation)
	now := time.Now()
	recent := e.boardActed[key][:0:0]
	for _, at := range e.boardActed[key] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= boardActionBurst || len(recent) > 0 && now.Sub(recent[len(recent)-1]) < boardActionGap {
		return "", "", nil, ErrBoardRateLimited
	}
	if e.boardActed == nil {
		e.boardActed = map[string][]time.Time{}
	}
	e.boardActed[key] = append(recent, now)
	release = func() {
		e.boardMu.Lock()
		defer e.boardMu.Unlock()
		times := e.boardActed[key]
		for i := len(times) - 1; i >= 0; i-- {
			if times[i].Equal(now) {
				e.boardActed[key] = append(times[:i:i], times[i+1:]...)
				break
			}
		}
	}
	return board.ConversationID, text, release, nil
}

var (
	ErrBoardRateLimited = errors.New("board action rate limited: at most one per second and 10 per minute")
	ErrBoardConflict    = errors.New("board changed since it was shown; reload it")
	ErrBoardNotFound    = errors.New("board does not exist")
	ErrBoardInvalid     = errors.New("invalid board request")
)

// BoardCall runs a board.* capability on behalf of conversation id.
func (e *Engine) BoardCall(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Scope      string          `json:"scope"`
		Title      *string         `json:"title"`
		HTML       *string         `json:"html"`
		Template   *string         `json:"template"`
		Data       json.RawMessage `json:"data"`
		ResetState bool            `json:"reset_state"`
	}
	if len(raw) > 0 {
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
	}
	root, isChild, err := e.boardRoot(ctx, id)
	if err != nil {
		return nil, err
	}
	conversation := root
	switch a.Scope {
	case "", boardScopeConv:
	case BoardScopeGlobal:
		conversation = ""
	default:
		return nil, fmt.Errorf("%s: scope must be conversation or global", method)
	}
	if method == "board.templates" {
		return json.Marshal(capabilityCatalog[method].Description)
	}
	if method == "board.read" {
		board, err := e.ReadBoard(ctx, conversation)
		if err != nil {
			return nil, err
		}
		return marshalBoard(board)
	}
	if method != "board.write" && method != "board.clear" {
		return nil, fmt.Errorf("unknown capability %q", method)
	}
	if isChild {
		return nil, fmt.Errorf("%s requires a root conversation; subagents may only read boards", method)
	}
	next := Board{}
	if method == "board.write" {
		html, template := deref(a.HTML), deref(a.Template)
		if (html == "") == (template == "") {
			return nil, errors.New("board.write: exactly one of html or template is required")
		}
		if template != "" && !boardTemplates[template] {
			return nil, fmt.Errorf("board.write: unknown template %q; use todo, actions, options, questionnaire, kanban, table or chart", template)
		}
		if template != "" && len(a.Data) > 0 && !json.Valid(a.Data) {
			return nil, errors.New("board.write: data must be JSON")
		}
		if html != "" && len(a.Data) > 0 {
			return nil, errors.New("board.write: data goes with template; embed data in html instead")
		}
		next = Board{Title: deref(a.Title), HTML: html, Template: template, Data: a.Data}
		if len(raw) > MaxBoardBytes {
			return nil, fmt.Errorf("board.write: arguments exceed %d encoded bytes", MaxBoardBytes)
		}
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	current, err := e.ReadBoard(ctx, conversation)
	if err != nil {
		return nil, err
	}
	next.Scope, next.ConversationID = current.Scope, root
	next.Revision = current.Revision + 1
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	value, err := marshalBoard(next)
	if err != nil {
		return nil, err
	}
	values := map[string]json.RawMessage{boardKey(conversation): value}
	// A new actions or options board is a new question: a kept choice would show it answered.
	if method == "board.clear" || a.ResetState || next.Template == "actions" || next.Template == "options" {
		values[boardKey(conversation)+"/state"] = json.RawMessage(`{}`)
	}
	if err := e.Store.PutStates(ctx, values); err != nil {
		return nil, err
	}
	e.observe(Event{Kind: EventBoardChanged, ConversationID: conversation, Status: next.Scope})
	return json.Marshal(map[string]any{"scope": next.Scope, "revision": next.Revision, "updated_at": next.UpdatedAt})
}

// boardRoot resolves a subagent to its root conversation, whose board it reads.
func (e *Engine) boardRoot(ctx context.Context, id string) (root string, isChild bool, err error) {
	root = id
	for e.Tasks != nil {
		parent, child, err := e.Tasks.Parent(ctx, root)
		if err != nil {
			return "", false, err
		}
		if !child {
			break
		}
		root, isChild = parent, true
	}
	return root, isChild, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// marshalBoard encodes without HTML escaping, so markup keeps its size on the Python RPC.
func marshalBoard(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
