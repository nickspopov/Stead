package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
)

// A board may work with the text files of one folder that the owner granted.
// The agent only asks (board.request_files); the owner answers in Stead's own
// interface (AnswerBoardAccess). Request and grant are one state row per board,
// kept over board.write and ended by board.clear or the loss of a named board's
// files. A call carries the revision and the grant that its document was shown
// with, so a document from before a rewrite, a revocation or another folder
// changes nothing.

const (
	boardModeRead      = "read"
	boardModeReadWrite = "read-write"
	boardFileBurst     = 60 // calls at once per board, then boardFileRate a second
	boardFileRate      = 10
	boardSearchCost    = 5
	// MaxBoardFilesBody bounds a call as JSON, which can take six bytes for one of text.
	MaxBoardFilesBody = 6*boardfiles.MaxFileBytes + 64<<10
)

func init() {
	registerCapabilities(Capability{"board.request_files", "Ask the owner to let a written board use the UTF-8 text files of one folder and its subfolders. This only asks: the owner sees the folder, mode and reason above the board and allows or refuses there; board.read shows files.grant and files.request (refused: true after a refusal). A new request replaces a waiting one; another folder or a wider mode needs a new approval. The grant stays when the board is rewritten and ends with board.clear. The board reloads when a folder is granted. Board code then calls window.SteadBoard.files, every method returning a promise: list(folder=\"\", {recursive}) -> {entries:[{path,type:file|folder,size,modified}],truncated}; read(path) -> {path,text,version}; write(path,text,version), create(path,text), rename(from,to,version) -> {path,version}; remove(path,version); search(query) -> {matches:[{path,terms,lines:[{line,text}],moreLines}],moreFiles,truncated}. Paths are relative to the folder. A failure is an Error whose code is no_access, read_only, stale, invalid, not_found, exists, conflict (changed since read: read again), too_large (over 1 MiB), not_text, rate_limited (60 calls at once, then 10 a second) or unavailable. Hidden names and symlinks are not available. Show file text with textContent, never as HTML: it could carry a script that uses the same access. Root conversations only; returns {status: pending|granted}.", map[string]string{"folder": "absolute path of an existing folder; not the home directory, a hidden folder or Stead's own data", "mode": "read (default) or read-write", "reason": "one short sentence for the owner, at most 300 bytes", "scope": "optional conversation (default) or global", "name": "optional named global board; implies scope global"}})
}

type boardFolder struct {
	ID      string `json:"id"`
	Folder  string `json:"folder"`
	Mode    string `json:"mode"`
	Reason  string `json:"reason,omitempty"`
	At      string `json:"at"`
	Refused bool   `json:"refused,omitempty"`
}

// boardAccess is the state row boardKey+"/files".
type boardAccess struct {
	Request *boardFolder `json:"request,omitempty"`
	Grant   *boardFolder `json:"grant,omitempty"`
}

// boardRate is a token bucket of file calls.
type boardRate struct {
	left float64
	at   time.Time
}

func (e *Engine) boardPolicy() (boardfiles.Policy, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return boardfiles.Policy{}, err
	}
	policy := boardfiles.Policy{Home: home, Protected: []string{filepath.Join(home, ".stead")}}
	for _, dir := range append([]string{e.Config.BoardHome}, e.Config.SteadDirs...) {
		if dir != "" {
			policy.Protected = append(policy.Protected, dir)
		}
	}
	return policy, nil
}

func decodeBoardAccess(raw json.RawMessage) (access boardAccess, err error) {
	if raw != nil {
		err = json.Unmarshal(raw, &access)
	}
	return access, err
}

// putBoardAccess stores a board's row and tells its viewers; the caller holds boardMu.
func (e *Engine) putBoardAccess(ctx context.Context, key string, board Board, access boardAccess) error {
	value, err := json.Marshal(access)
	if err != nil {
		return err
	}
	if err = e.Store.PutState(ctx, boardKey(key)+"/files", value); err != nil {
		return err
	}
	event := Event{Kind: EventBoardChanged, Status: board.Scope}
	if board.Scope == boardScopeConv {
		event.ConversationID = key
	}
	e.observe(event)
	return nil
}

func (e *Engine) requestBoardFiles(ctx context.Context, id string, raw json.RawMessage) (json.RawMessage, error) {
	const method = "board.request_files"
	var a struct {
		Folder string `json:"folder"`
		Mode   string `json:"mode"`
		Reason string `json:"reason"`
		Scope  string `json:"scope"`
		Name   string `json:"name"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, fmt.Errorf("%s: %w", method, argumentError{err})
	}
	root, child, err := e.boardRoot(ctx, id)
	if err != nil {
		return nil, err
	}
	if child {
		return nil, fmt.Errorf("%s requires a root conversation; subagents may only read boards", method)
	}
	key, err := boardTarget(root, a.Scope, a.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if a.Mode == "" {
		a.Mode = boardModeRead
	}
	if a.Mode != boardModeRead && a.Mode != boardModeReadWrite {
		return nil, fmt.Errorf("%s: mode must be read or read-write", method)
	}
	if a.Reason = boardLabel(a.Reason); a.Reason == "" || len(a.Reason) > 300 {
		return nil, fmt.Errorf("%s: reason must be 1..300 bytes of text for the owner", method)
	}
	policy, err := e.boardPolicy()
	if err != nil {
		return nil, err
	}
	folder, err := policy.Resolve(a.Folder)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, err := e.readBoard(ctx, key)
	if err != nil {
		return nil, err
	}
	if !boardHasContent(board) {
		return nil, fmt.Errorf("%s: %w; write it first", method, ErrBoardNotFound)
	}
	access, err := decodeBoardAccess(board.Files)
	if err != nil {
		return nil, err
	}
	if g := access.Grant; g != nil && g.Folder == folder && (g.Mode == a.Mode || g.Mode == boardModeReadWrite) {
		return json.RawMessage(`{"status":"granted"}`), nil
	}
	// The same question again keeps its id, so a dialog the owner has open stays valid.
	if r := access.Request; r == nil || r.Refused || r.Folder != folder || r.Mode != a.Mode || r.Reason != a.Reason {
		access.Request = &boardFolder{ID: rand.Text(), Folder: folder, Mode: a.Mode, Reason: a.Reason, At: time.Now().UTC().Format(time.RFC3339)}
		if err = e.putBoardAccess(ctx, key, board, access); err != nil {
			return nil, err
		}
	}
	return json.RawMessage(`{"status":"pending"}`), nil
}

// AnswerBoardAccess applies the owner's answer. id is the request (allow,
// refuse) or the grant (revoke) that the owner was shown.
func (e *Engine) AnswerBoardAccess(ctx context.Context, key, id, action string) error {
	policy, err := e.boardPolicy()
	if err != nil {
		return err
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, err := e.readBoard(ctx, key)
	if err != nil {
		return err
	}
	if !boardHasContent(board) {
		return ErrBoardNotFound
	}
	access, err := decodeBoardAccess(board.Files)
	if err != nil {
		return err
	}
	shown := access.Request
	switch action {
	case "allow", "refuse":
		if shown != nil && shown.Refused {
			shown = nil
		}
	case "revoke":
		shown = access.Grant
	default:
		return fmt.Errorf("%w: action must be allow, refuse or revoke", ErrBoardInvalid)
	}
	if shown == nil || shown.ID != id {
		return ErrBoardAccessChanged
	}
	switch action {
	case "allow":
		if folder, err := policy.Resolve(shown.Folder); err != nil {
			return fmt.Errorf("%w: %v", ErrBoardInvalid, err)
		} else if folder != shown.Folder {
			return ErrBoardAccessChanged
		}
		grant := *shown
		grant.At = time.Now().UTC().Format(time.RFC3339)
		// The id stands for the folder: documents shown with it go on after a change of mode.
		if access.Grant != nil && access.Grant.Folder == grant.Folder {
			grant.ID = access.Grant.ID
		}
		access = boardAccess{Grant: &grant}
	case "refuse":
		shown.Refused = true
	case "revoke":
		access.Grant = nil
	}
	return e.putBoardAccess(ctx, key, board, access)
}

// boardFilesGrant returns the grant of a call from the document at revision
// that was shown with grant id; the caller holds boardMu.
func (e *Engine) boardFilesGrant(ctx context.Context, key string, revision int64, id string) (*boardFolder, error) {
	board, err := e.currentBoard(ctx, key, revision)
	if errors.Is(err, ErrBoardConflict) || errors.Is(err, ErrBoardNotFound) {
		return nil, &boardfiles.Error{Code: boardfiles.Stale, Message: "the board changed since it was shown"}
	}
	if err != nil {
		return nil, err
	}
	access, err := decodeBoardAccess(board.Files)
	if err != nil {
		return nil, err
	}
	if access.Grant == nil || access.Grant.ID != id {
		return nil, &boardfiles.Error{Code: boardfiles.NoAccess, Message: "the owner has not given this board access to a folder"}
	}
	return access.Grant, nil
}

// admitBoardFiles takes cost calls from the board's allowance; the caller holds boardMu.
func (e *Engine) admitBoardFiles(key string, cost float64) error {
	now := time.Now()
	rate, ok := e.boardFileRates[key]
	if !ok {
		rate = boardRate{left: boardFileBurst, at: now}
	}
	rate.left = min(boardFileBurst, rate.left+now.Sub(rate.at).Seconds()*boardFileRate)
	rate.at = now
	admitted := rate.left >= cost
	if admitted {
		rate.left -= cost
	}
	if e.boardFileRates == nil {
		e.boardFileRates = map[string]boardRate{}
	}
	e.boardFileRates[key] = rate
	if !admitted {
		return &boardfiles.Error{Code: boardfiles.RateLimited, Message: "too many file calls; try again in a moment"}
	}
	return nil
}

// BoardFiles runs one SteadBoard.files call of the document at revision, shown
// with the grant grantID. Refusals are *boardfiles.Error.
func (e *Engine) BoardFiles(ctx context.Context, key string, revision int64, grantID, op string, raw json.RawMessage) (any, error) {
	var a struct {
		Path      string `json:"path"`
		Text      string `json:"text"`
		Version   string `json:"version"`
		To        string `json:"to"`
		Recursive bool   `json:"recursive"`
		Query     string `json:"query"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, &boardfiles.Error{Code: boardfiles.Invalid, Message: "the arguments have a wrong type or name"}
	}
	change, cost := false, 1.0
	switch op {
	case "list", "read":
	case "search":
		cost = boardSearchCost
	case "write", "create", "rename", "remove":
		change = true
	default:
		return nil, &boardfiles.Error{Code: boardfiles.Invalid, Message: "there is no such file operation"}
	}
	e.boardMu.Lock()
	err := e.admitBoardFiles(boardKey(key), cost)
	var grant *boardFolder
	if err == nil {
		grant, err = e.boardFilesGrant(ctx, key, revision, grantID)
	}
	e.boardMu.Unlock()
	if err != nil {
		return nil, err
	}
	if change && grant.Mode != boardModeReadWrite {
		return nil, &boardfiles.Error{Code: boardfiles.ReadOnly, Message: "the owner gave this board read access only"}
	}
	policy, err := e.boardPolicy()
	if err != nil {
		return nil, err
	}
	folder, err := policy.Open(grant.Folder)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	// Under boardMu, so once a revocation or a rewrite has returned, no change
	// of an older document follows it.
	commit := func(do func() error) error {
		e.boardMu.Lock()
		defer e.boardMu.Unlock()
		now, err := e.boardFilesGrant(ctx, key, revision, grantID)
		if err != nil {
			return err
		}
		if now.Mode != grant.Mode {
			return &boardfiles.Error{Code: boardfiles.NoAccess, Message: "the owner changed this board's access"}
		}
		return do()
	}
	var out any
	switch op {
	case "list":
		out, err = folder.List(ctx, a.Path, a.Recursive)
	case "read":
		out, err = folder.Read(a.Path)
	case "search":
		out, err = folder.Search(ctx, a.Query)
	case "write":
		out, err = folder.Write(a.Path, a.Text, a.Version, commit)
	case "create":
		out, err = folder.Create(a.Path, a.Text, commit)
	case "rename":
		out, err = folder.Rename(a.Path, a.To, a.Version, commit)
	case "remove":
		out, err = folder.Remove(a.Path, a.Version, commit)
	}
	if err == nil && !change {
		err = commit(func() error { return nil })
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
