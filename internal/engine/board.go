package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"
	"unicode"
)

// Boards are Stead's owner-facing HTML surfaces: the unnamed global board, named
// global boards and one board per root conversation. A board is addressed by its
// key: "" for the unnamed global board, "global:<slug>" for a named one, else a
// conversation ID. Unnamed and conversation boards are a SQLite state row each;
// a named board is a project directory (board_project.go). The persisted UI state
// (SteadBoard.state), pushed data and source spec are separate rows, so a
// board.write can keep the state.

const (
	// MaxBoardBytes bounds the JSON-encoded board.write arguments, so a board
	// plus published data and its state always fits kernel.MaxBoardHostBytes on board.read.
	MaxBoardBytes      = 1 << 20
	MaxBoardStateBytes = 256 << 10
	EventBoardChanged  = "board.changed"
	EventBoardState    = "board.state"
	BoardScopeGlobal   = "global"
	boardNamedPrefix   = BoardScopeGlobal + ":"
	boardScopeConv     = "conversation"
	boardActionGap     = time.Second
	boardActionBurst   = 10
	// MaxBoardActionBytes is the input bound of the local API (128 KiB), header included.
	MaxBoardActionBytes = 128 << 10
	boardPinsKey        = "board/pins"
)

func init() {
	scope := "optional conversation (default; a subagent reads its root conversation's board) or global"
	name := "optional named global board (lowercase letters, digits, _ and -, at most 64, starting with a letter or digit); implies scope global"
	registerCapabilities(
		Capability{"board.write", "Replace a board shown to the owner beside the chat (desktop Board tab, a narrow strip; global boards: Board page) with your own HTML document (sandboxed, inline CSS/JS only, no network) or a template with data; never blocks. A named global board is a project directory boards/<name>/ in the agent home (board.json, index.html; edits to these files show on the next read, other files there are yours); actions on it go to the conversation that first wrote it unless rebind. Recipes: todo for checklists, actions for a yes/no confirmation, options for choosing a direction, questionnaire for several open questions. Inside the board, window.SteadBoard offers templates.{todo,actions,options,questionnaire,kanban,table,chart}(el, data), state.get()/set(obj) persisted per board, onData(fn) called with the board's data first and again on every update, files for the text, pictures, video and audio of a folder the owner grants (see board.request_files), and send(payload, {label}) which arrives later as a [board action: label] input. HTML text {{ path }} and <progress value=\"{{ path }}\" max=\"{{ path }}\"> fill from the data. Live data: source names one data source (its value is the data, alias $), sources maps aliases to sources (data is an object by alias, paths like alias.x); a source is a shared source name or inline {python or command, refresh, timeout}; a board without sources takes board.publish. Forwarded only after an owner click or key in the board (sends within the next few seconds also pass); at most one action per second and 10 per minute. Keeps the persisted state unless reset_state (always reset for actions and options). Arguments at most 1 MiB encoded. Root conversations only (any origin; the owner answers in the desktop app; from Slack, say in the thread that the board is waiting); returns {scope, revision}.", map[string]string{"html": "complete HTML document or fragment, or use template", "template": "todo, actions, options, questionnaire, kanban, table or chart, or use html", "data": "template data object (see board.templates), or initial data for html", "source": "optional data source: shared source name or inline {python|command, refresh, timeout}", "sources": "optional {alias: source} for several data sources", "title": "optional board title", "scope": scope, "name": name, "rebind": "optional bool, default false: send a named board's actions to this conversation from now on", "reset_state": "optional bool, default false: clear the persisted SteadBoard.state"}},
		Capability{"board.read", "Read a board: title, html or template, data (the last board.publish if there was one), revision, updated_at, live, files (requested and granted folder access) and the owner's persisted SteadBoard.state (ticked todos, moved cards, draft answers).", map[string]string{"scope": scope, "name": name}},
		Capability{"board.list", "List the global boards (unnamed and named) with content: scope, name, title, conversation_id (receives actions) and revision.", map[string]string{}},
		Capability{"board.clear", "Clear a board, its persisted state, data sources and file access (root conversations only); other files of a named board's directory stay.", map[string]string{"scope": scope, "name": name}},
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
	Name           string          `json:"name,omitempty"`
	Live           bool            `json:"live,omitempty"`
	// Files is the board's file access, a boardAccess: what the agent asked for and the owner granted.
	Files json.RawMessage `json:"files,omitempty"`
}

// BoardSummary lists a global board; Scope is its full key on the wire.
type BoardSummary struct {
	Scope          string `json:"scope"`
	Name           string `json:"name"`
	Title          string `json:"title"`
	ConversationID string `json:"conversation_id"`
	Revision       int64  `json:"revision"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	Pinned         int64  `json:"pinned,omitempty"`
}

// boardSlug reports whether s names a named global board.
func boardSlug(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || i > 0 && (r == '_' || r == '-')) {
			return false
		}
	}
	return true
}

// boardName returns the slug of a named board key; a malformed one is invalid.
func boardName(key string) (slug string, named bool, err error) {
	slug, named = strings.CutPrefix(key, boardNamedPrefix)
	if named && !boardSlug(slug) {
		return "", false, fmt.Errorf("%w: board name must be 1..64 of a-z, 0-9, _ and -, starting with a letter or digit", ErrBoardInvalid)
	}
	return slug, named, nil
}

// boardKey is the state key prefix of a board; the three kinds never share one.
func boardKey(key string) string {
	if key == "" {
		return "board/global"
	}
	if slug, ok := strings.CutPrefix(key, boardNamedPrefix); ok {
		return "board/named/" + slug
	}
	return "board/conversation/" + key
}

func boardHasContent(board Board) bool { return board.HTML != "" || board.Template != "" }

// ReadBoard returns the board of key. A board never written has revision 0.
func (e *Engine) ReadBoard(ctx context.Context, key string) (Board, error) {
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	return e.readBoard(ctx, key)
}

// readBoard is ReadBoard for callers holding boardMu.
func (e *Engine) readBoard(ctx context.Context, key string) (Board, error) {
	board, _, err := e.readBoardWithSources(ctx, key)
	return board, err
}

// readBoardWithSources reads a board and its stored source spec (or nil) from
// one snapshot; the caller holds boardMu.
func (e *Engine) readBoardWithSources(ctx context.Context, key string) (Board, json.RawMessage, error) {
	slug, named, err := boardName(key)
	if err != nil {
		return Board{}, nil, err
	}
	var board Board
	var sources json.RawMessage
	switch {
	case named:
		board, sources, err = e.readBoardProject(ctx, slug)
	case key == "":
		board, err = e.readBoardRow(ctx, key, Board{Scope: BoardScopeGlobal})
	default:
		board, err = e.readBoardRow(ctx, key, Board{Scope: boardScopeConv, ConversationID: key})
	}
	if err != nil || board.Revision == 0 {
		return board, nil, err
	}
	if !named && board.Live {
		if sources, err = e.Store.GetState(ctx, boardKey(key)+"/sources"); err != nil {
			return board, nil, err
		}
	}
	if board.State, err = e.Store.GetState(ctx, boardKey(key)+"/state"); err != nil {
		return board, nil, err
	}
	board.Files, err = e.boardAccessRow(ctx, key, board.Name)
	return board, sources, err
}

func (e *Engine) readBoardRow(ctx context.Context, key string, board Board) (Board, error) {
	raw, err := e.Store.GetState(ctx, boardKey(key))
	if err != nil || raw == nil {
		return board, err
	}
	return board, json.Unmarshal(raw, &board)
}

// ListBoards returns the global boards with content or file access, the unnamed one first, then by name.
// A named board whose files or access row do not parse is left out; reading it reports why.
func (e *Engine) ListBoards(ctx context.Context) ([]BoardSummary, error) {
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	pinOrder := map[string]int64{}
	pins, err := e.boardPins(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "board: pins unreadable: %v\n", err)
	} else {
		for i, scope := range pins {
			pinOrder[scope] = int64(i + 1)
		}
	}
	boards := []BoardSummary{}
	global, err := e.readBoard(ctx, "")
	if err != nil {
		return nil, err
	}
	if boardHasContent(global) {
		boards = append(boards, e.boardSummary(ctx, "", global, pinOrder[global.Scope]))
	}
	slugs, err := e.boardProjects()
	if err != nil {
		return nil, err
	}
	for _, slug := range slugs {
		raw, err := e.boardAccessRow(ctx, boardNamedPrefix+slug, slug)
		if errors.Is(err, errBoardAccessUnreadable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		access, err := decodeBoardAccess(raw)
		if err != nil {
			return nil, err
		}
		// A board that lost its content but has a grant stays, so that the owner can revoke it.
		if board, _, err := e.readBoardProject(ctx, slug); err == nil && (boardHasContent(board) || access.Grant != nil) {
			boards = append(boards, e.boardSummary(ctx, boardNamedPrefix+slug, board, pinOrder[board.Scope]))
		}
	}
	return boards, nil
}

func newerTimestamp(a, b string) string {
	if b == "" {
		return a
	}
	if a == "" {
		return b
	}
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA == nil && errB == nil && tb.After(ta) {
		return b
	}
	return a
}

func (e *Engine) boardSummary(ctx context.Context, key string, b Board, pinned int64) BoardSummary {
	updated := b.UpdatedAt
	if !b.Live {
		if push, err := e.publishedData(ctx, key); err == nil && push.Revision == b.Revision {
			updated = newerTimestamp(updated, push.UpdatedAt)
		}
	}
	return BoardSummary{Scope: b.Scope, Name: b.Name, Title: b.Title, ConversationID: b.ConversationID, Revision: b.Revision, UpdatedAt: updated, Pinned: pinned}
}

// errBoardPinsDamaged: the record was read but is no list of pins, so a new pin may replace it.
var errBoardPinsDamaged = errors.New("board pins are damaged")

func (e *Engine) boardPins(ctx context.Context) ([]string, error) {
	raw, err := e.Store.GetState(ctx, boardPinsKey)
	if err != nil || raw == nil {
		return nil, err
	}
	var pins []string
	if err := json.Unmarshal(raw, &pins); err != nil {
		return nil, fmt.Errorf("%w: %v", errBoardPinsDamaged, err)
	}
	return pins, nil
}

func (e *Engine) saveBoardPins(ctx context.Context, pins []string) error {
	raw, err := json.Marshal(pins)
	if err != nil {
		return err
	}
	return e.Store.PutState(context.WithoutCancel(ctx), boardPinsKey, raw)
}

// PinBoard pins or unpins one global board for every client. Pins are stored in
// their own state key (board/pins) so an older release ignores them on rollback.
func (e *Engine) PinBoard(ctx context.Context, key string, pinned bool) error {
	slug, named, err := boardName(key)
	if err != nil {
		return err
	}
	if key != "" && !named {
		return fmt.Errorf("%w: only global boards can be pinned", ErrBoardInvalid)
	}
	scope := BoardScopeGlobal
	if named {
		scope = boardNamedPrefix + slug
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	if pinned {
		board, err := e.readBoard(ctx, key)
		if err != nil {
			return err
		}
		if !boardHasContent(board) {
			return ErrBoardNotFound
		}
	}
	pins, err := e.boardPins(ctx)
	if errors.Is(err, errBoardPinsDamaged) {
		fmt.Fprintf(os.Stderr, "board: replacing the pins record: %v\n", err)
	} else if err != nil {
		return err
	}
	idx := -1
	for i, s := range pins {
		if s == scope {
			idx = i
			break
		}
	}
	changed := false
	if pinned && idx < 0 {
		pins = append(pins, scope)
		changed = true
	} else if !pinned && idx >= 0 {
		pins = append(pins[:idx], pins[idx+1:]...)
		changed = true
	}
	if !changed {
		return nil
	}
	if err := e.saveBoardPins(ctx, pins); err != nil {
		return err
	}
	e.observe(Event{Kind: EventSnapshotInvalidate, Sections: []string{"boards"}})
	return nil
}

// SetBoardState replaces the persisted UI state of the board at revision.
func (e *Engine) SetBoardState(ctx context.Context, key string, revision int64, state json.RawMessage) error {
	if len(state) > MaxBoardStateBytes {
		return fmt.Errorf("%w: state exceeds %d bytes", ErrBoardInvalid, MaxBoardStateBytes)
	}
	var object map[string]any
	if err := json.Unmarshal(state, &object); err != nil || object == nil {
		return fmt.Errorf("%w: state must be a JSON object", ErrBoardInvalid)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, err := e.currentBoard(ctx, key, revision)
	if err != nil {
		return err
	}
	stateKey := boardKey(key) + "/state"
	if prevRaw, gerr := e.Store.GetState(ctx, stateKey); gerr == nil && len(prevRaw) > 0 {
		var prevObj map[string]any
		if json.Unmarshal(prevRaw, &prevObj) == nil && reflect.DeepEqual(prevObj, object) {
			return nil
		}
	}
	if err := e.Store.PutState(ctx, stateKey, state); err != nil {
		return err
	}
	conversation := key
	if board.Scope == BoardScopeGlobal || strings.HasPrefix(board.Scope, BoardScopeGlobal+":") {
		conversation = ""
	}
	e.observe(Event{Kind: EventBoardState, ConversationID: conversation, Status: board.Scope})
	return nil
}

// currentBoard returns the board when it has content at exactly revision; the caller holds boardMu.
func (e *Engine) currentBoard(ctx context.Context, key string, revision int64) (Board, error) {
	board, _, err := e.currentBoardWithSources(ctx, key, revision)
	return board, err
}

// currentBoardWithSources is currentBoard with the source spec of the same snapshot.
func (e *Engine) currentBoardWithSources(ctx context.Context, key string, revision int64) (Board, json.RawMessage, error) {
	board, sources, err := e.readBoardWithSources(ctx, key)
	switch {
	case err != nil:
		return board, nil, err
	case board.Revision == 0 || !boardHasContent(board):
		return board, nil, ErrBoardNotFound
	case board.Revision != revision:
		return board, nil, fmt.Errorf("%w: shown revision %d, current %d", ErrBoardConflict, revision, board.Revision)
	}
	return board, sources, nil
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
func (e *Engine) BoardAction(ctx context.Context, key string, revision int64, label string, payload json.RawMessage) (target, text string, release func(), err error) {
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
	board, err := e.currentBoard(ctx, key, revision)
	if err != nil {
		return "", "", nil, err
	}
	if board.ConversationID == "" {
		return "", "", nil, fmt.Errorf("%w: no conversation owns this board yet; write it with board.write", ErrBoardInvalid)
	}
	text = fmt.Sprintf("[board action: %s] (%s board %q, revision %d)\n%s", label, board.Scope, board.Title, board.Revision, compact)
	if len(text) > MaxBoardActionBytes {
		return "", "", nil, fmt.Errorf("%w: action exceeds %d bytes", ErrBoardInvalid, MaxBoardActionBytes)
	}
	key = boardKey(key)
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
	// ErrBoardAccessChanged refuses an answer to a request or grant that is no longer there.
	ErrBoardAccessChanged = errors.New("the request for file access changed since it was shown; look at it again")
	ErrBoardInvalid       = errors.New("invalid board request")
)

// BoardCall runs a board.* capability on behalf of conversation id.
func (e *Engine) BoardCall(ctx context.Context, id, method string, raw json.RawMessage) (_ json.RawMessage, err error) {
	if method == "board.request_files" {
		return e.requestBoardFiles(ctx, id, raw)
	}
	var a struct {
		Scope      string          `json:"scope"`
		Name       string          `json:"name"`
		Title      *string         `json:"title"`
		HTML       *string         `json:"html"`
		Template   *string         `json:"template"`
		Data       json.RawMessage `json:"data"`
		Source     json.RawMessage `json:"source"`
		Sources    json.RawMessage `json:"sources"`
		Rebind     bool            `json:"rebind"`
		ResetState bool            `json:"reset_state"`
	}
	if len(raw) > 0 {
		if err := strictHarnessJSON(raw, &a); err != nil {
			return nil, fmt.Errorf("%s: %w", method, argumentError{err})
		}
	}
	root, isChild, err := e.boardRoot(ctx, id)
	if err != nil {
		return nil, err
	}
	key, err := boardTarget(root, a.Scope, a.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	switch method {
	case "board.templates":
		return json.Marshal(capabilityCatalog[method].Description)
	case "board.list":
		boards, err := e.ListBoards(ctx)
		if err != nil {
			return nil, err
		}
		return json.Marshal(boards)
	case "board.read":
		e.boardMu.Lock()
		defer e.boardMu.Unlock()
		board, err := e.readBoard(ctx, key)
		if err != nil {
			return nil, err
		}
		if boardHasContent(board) && !board.Live {
			push, err := e.publishedData(ctx, key)
			if err != nil {
				return nil, err
			}
			if push.Revision == board.Revision {
				board.Data, board.UpdatedAt = push.Data, push.UpdatedAt
			}
		}
		return marshalBoard(board)
	case "board.write", "board.clear":
	default:
		return nil, fmt.Errorf("unknown capability %q", method)
	}
	if isChild {
		return nil, fmt.Errorf("%s requires a root conversation; subagents may only read boards", method)
	}
	next := Board{}
	var sources json.RawMessage
	if method == "board.write" {
		html, template := deref(a.HTML), deref(a.Template)
		if (html == "") == (template == "") {
			return nil, errors.New("board.write: exactly one of html or template is required")
		}
		if template != "" && !boardTemplates[template] {
			return nil, fmt.Errorf("board.write: unknown template %q; use todo, actions, options, questionnaire, kanban, table or chart", template)
		}
		if len(a.Data) > 0 && !json.Valid(a.Data) {
			return nil, errors.New("board.write: data must be JSON")
		}
		if len(raw) > MaxBoardBytes {
			return nil, fmt.Errorf("board.write: arguments exceed %d encoded bytes", MaxBoardBytes)
		}
		if sources, err = e.prepareBoardSources(a.Source, a.Sources, a.Data); err != nil {
			return nil, fmt.Errorf("board.write: %w", err)
		}
		next = Board{Title: deref(a.Title), HTML: html, Template: template, Data: a.Data, Live: len(sources) > 0}
	}
	defer func() { // after the unlock
		if err == nil {
			err = e.awaitBoardFileChange(ctx, key) // of the document this call replaced
		}
	}()
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	var current Board
	if a.Name != "" {
		// Only the managed row: a write or clear must repair a project whose files no longer read.
		meta, err := e.readBoardMeta(ctx, key)
		if err != nil {
			return nil, err
		}
		// Ends the access of an earlier directory before this call puts content in another.
		if _, err = e.boardAccessRow(ctx, key, a.Name); err != nil {
			return nil, err
		}
		current = Board{Scope: key, Name: a.Name, Revision: meta.Revision, ConversationID: meta.ConversationID, Live: true}
	} else if current, err = e.readBoard(ctx, key); err != nil {
		return nil, err
	}
	next.Scope, next.Name, next.ConversationID = current.Scope, current.Name, root
	if current.Name != "" && current.ConversationID != "" && !a.Rebind {
		next.ConversationID = current.ConversationID
	}
	next.Revision = current.Revision + 1
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prefix := boardKey(key)
	values := map[string]json.RawMessage{prefix + "/push": json.RawMessage(`{}`)}
	// A new actions or options board is a new question: a kept choice would show it answered.
	if method == "board.clear" || a.ResetState || next.Template == "actions" || next.Template == "options" {
		values[prefix+"/state"] = json.RawMessage(`{}`)
	}
	if method == "board.clear" || next.Name != "" && e.boardProjectGone(next.Name) {
		values[prefix+"/files"] = json.RawMessage(`null`)
	}
	if next.Name != "" {
		values[prefix], err = e.writeBoardProject(next, sources)
	} else {
		values[prefix], err = marshalBoard(next)
		values[prefix+"/sources"] = json.RawMessage(`null`)
		if sources != nil {
			values[prefix+"/sources"] = sources
		}
	}
	if err == nil {
		err = e.Store.PutStates(ctx, values)
	}
	if err != nil {
		return nil, err
	}
	if current.Live {
		if err := e.forgetBoardSources(ctx, key); err != nil {
			return nil, err
		}
	}
	conversation := key
	if next.Name != "" {
		conversation = ""
	}
	e.observe(Event{Kind: EventBoardChanged, ConversationID: conversation, Status: next.Scope})
	return json.Marshal(map[string]any{"scope": next.Scope, "revision": next.Revision, "updated_at": next.UpdatedAt})
}

// boardTarget returns the key of the board that a call of conversation root names.
func boardTarget(root, scope, name string) (string, error) {
	switch {
	case name != "":
		if scope != "" && scope != BoardScopeGlobal {
			return "", errors.New("a named board is global")
		}
		key := boardNamedPrefix + name
		_, _, err := boardName(key)
		return key, err
	case scope == "" || scope == boardScopeConv:
		return root, nil
	case scope == BoardScopeGlobal:
		return "", nil
	}
	return "", errors.New("scope must be conversation or global")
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
