package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
)

// A board may work with the text files of one folder that the owner granted and,
// if the grant says so, read its pictures, video and audio and add pictures.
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
	registerCapabilities(Capability{"board.request_files", "Ask the owner to let a written board use the UTF-8 text files of one folder and its subfolders and, with media, also its pictures, video and audio. This only asks: the owner sees the folder, mode and reason above the board and allows or refuses there; board.read shows files.grant and files.request (refused: true after a refusal). A new request replaces a waiting one; another folder, a wider mode or media needs a new approval. Ask for everything the board needs: what is allowed replaces the earlier grant. The grant stays when the board is rewritten and ends with board.clear. The board reloads when a folder is granted. Board code then calls window.SteadBoard.files, every method returning a promise: list(folder=\"\", {recursive}) -> {entries:[{path,type:file|folder,size,modified}],truncated}; read(path) -> {path,text,version}; write(path,text,version), create(path,text), rename(from,to,version) -> {path,version}; remove(path,version); readMedia(path) -> {path,blob}, for URL.createObjectURL in <img>, <video> and <audio> (call URL.revokeObjectURL when done; pictures up to 50 MiB, video and audio up to 500 MiB); createPicture(path,blob) -> {path} (up to 20 MiB); search(query of up to 16 words, files up to 256 KiB) -> {matches:[{path,terms,lines:[{line,text}],moreLines}],moreFiles,truncated}. Paths are relative to the folder. A failure is an Error whose code is no_access, read_only, stale, invalid, not_found, exists, conflict (changed since read: read again), too_large (text over 1 MiB, media over its limit), not_text, not_media (not named like a picture, video or audio file), text_only (media not granted; the owner then sees the question above the board, unless one waits or was refused), rate_limited (60 calls at once, then 10 a second) or unavailable. Hidden names and symlinks are not available. Show file text with textContent, never as HTML: it could carry a script that uses the same access. Root conversations only; returns {status: pending|granted}.", map[string]string{"folder": "absolute path of an existing folder; not the home directory, a hidden folder or Stead's own data", "mode": "read (default) or read-write", "media": "optional bool, default false: also read pictures, video and audio and, with read-write, add pictures", "reason": "one short sentence for the owner, at most 300 bytes", "scope": "optional conversation (default) or global", "name": "optional named global board; implies scope global"}})
}

var (
	errBoardReadOnly = &boardfiles.Error{Code: boardfiles.ReadOnly, Message: "the owner gave this board read access only"}
	errBoardTextOnly = &boardfiles.Error{Code: boardfiles.TextOnly, Message: "the owner allowed text files only; pictures, video and audio need the owner's approval above the board (the agent asks with board.request_files and media=true)"}
)

type boardFolder struct {
	ID     string `json:"id"`
	Folder string `json:"folder"`
	Mode   string `json:"mode"`
	// Media is false in what was granted before boards could use media: text only.
	Media   bool   `json:"media,omitempty"`
	Reason  string `json:"reason,omitempty"`
	At      string `json:"at"`
	Refused bool   `json:"refused,omitempty"`
	// Identity is the folder's, and Project that of a named board's directory:
	// neither a folder nor a board that takes the other's name has its access.
	Identity string `json:"identity"`
	Project  string `json:"project,omitempty"`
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

var errBoardAccessUnreadable = errors.New("the board's file access row does not parse")

func decodeBoardAccess(raw json.RawMessage) (access boardAccess, err error) {
	if raw != nil {
		err = json.Unmarshal(raw, &access)
	}
	return access, err
}

// boardAccessRow reads a board's request and grant, nil for none. What was
// given to an earlier directory of the same name ends here. A row that does not
// parse is errBoardAccessUnreadable. The caller holds boardMu.
func (e *Engine) boardAccessRow(ctx context.Context, key, slug string) (json.RawMessage, error) {
	raw, err := e.Store.GetState(ctx, boardKey(key)+"/files")
	if err != nil || raw == nil || string(raw) == "null" {
		return nil, err
	}
	access, err := decodeBoardAccess(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBoardAccessUnreadable, err)
	}
	project := e.boardProjectIdentity(slug)
	for _, folder := range []*boardFolder{access.Request, access.Grant} {
		if folder != nil && folder.Project != project {
			// Ended for good, also if the earlier directory comes back.
			return nil, e.Store.PutState(ctx, boardKey(key)+"/files", json.RawMessage(`null`))
		}
	}
	return raw, nil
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
		Media  bool   `json:"media"`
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
	folder, identity, err := policy.Resolve(a.Folder)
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
	if g := access.Grant; g != nil && g.Folder == folder && g.Identity == identity && (g.Mode == a.Mode || g.Mode == boardModeReadWrite) && (g.Media || !a.Media) {
		return json.RawMessage(`{"status":"granted"}`), nil
	}
	// The same question again keeps its id, so a dialog the owner has open stays valid.
	if r := access.Request; r == nil || r.Refused || r.Folder != folder || r.Identity != identity || r.Mode != a.Mode || r.Media != a.Media || r.Reason != a.Reason {
		access.Request = &boardFolder{ID: rand.Text(), Identity: identity, Project: e.boardProjectIdentity(board.Name), Folder: folder, Mode: a.Mode, Media: a.Media, Reason: a.Reason, At: time.Now().UTC().Format(time.RFC3339)}
		if err = e.putBoardAccess(ctx, key, board, access); err != nil {
			return nil, err
		}
	}
	return json.RawMessage(`{"status":"pending"}`), nil
}

// AnswerBoardAccess applies the owner's answer. id is the request (allow,
// allow-media for one that includes media, refuse) or the grant (revoke) that the
// owner was shown. When it returns, no change under a revoked grant can follow.
func (e *Engine) AnswerBoardAccess(ctx context.Context, key, id, action string) error {
	allow := action == "allow" || action == "allow-media"
	if !allow && action != "refuse" && action != "revoke" {
		return fmt.Errorf("%w: action must be allow, allow-media, refuse or revoke", ErrBoardInvalid)
	}
	if allow {
		// Outside the lock: the folder can be on a slow disk.
		_, _, shown, err := e.shownBoardFolder(ctx, key, id, action)
		if err != nil {
			return err
		}
		if shown.Media != (action == "allow-media") {
			// A page from before boards could use media calls every request one for text.
			return fmt.Errorf("%w: this request includes pictures, video and audio; reload Stead to see all of it", ErrBoardAccessChanged)
		}
		policy, err := e.boardPolicy()
		if err != nil {
			return err
		}
		folder, identity, err := policy.Resolve(shown.Folder)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBoardInvalid, err)
		}
		if folder != shown.Folder || identity != shown.Identity {
			return ErrBoardAccessChanged
		}
	}
	if err := e.answerBoardAccess(ctx, key, id, action); err != nil {
		return err
	}
	if action == "refuse" {
		return nil
	}
	return e.awaitBoardFileChange(ctx, key)
}

func (e *Engine) shownBoardFolder(ctx context.Context, key, id, action string) (Board, boardAccess, *boardFolder, error) {
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	return e.readShownBoardFolder(ctx, key, id, action)
}

// readShownBoardFolder returns the request or grant that id names; the caller holds boardMu.
func (e *Engine) readShownBoardFolder(ctx context.Context, key, id, action string) (board Board, access boardAccess, shown *boardFolder, err error) {
	if action == "revoke" {
		// The row alone decides: a board whose files do not parse can lose its access too.
		slug, named, err := boardName(key)
		if err != nil {
			return board, access, nil, err
		}
		switch {
		case named:
			board.Scope = key
		case key == "":
			board.Scope = BoardScopeGlobal
		default:
			board.Scope, slug = boardScopeConv, ""
		}
		if board.Files, err = e.boardAccessRow(ctx, key, slug); err != nil {
			return board, access, nil, err
		}
	} else if board, err = e.readBoard(ctx, key); err != nil {
		return board, access, nil, err
	} else if !boardHasContent(board) {
		return board, access, nil, ErrBoardNotFound
	}
	if access, err = decodeBoardAccess(board.Files); err != nil {
		return board, access, nil, err
	}
	shown = access.Request
	if action == "revoke" {
		shown = access.Grant
	}
	if shown == nil || shown.ID != id || shown.Refused {
		return board, access, nil, ErrBoardAccessChanged
	}
	return board, access, shown, nil
}

func (e *Engine) answerBoardAccess(ctx context.Context, key, id, action string) error {
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, access, shown, err := e.readShownBoardFolder(ctx, key, id, action)
	if err != nil {
		return err
	}
	switch action {
	case "allow", "allow-media":
		grant := *shown
		grant.At = time.Now().UTC().Format(time.RFC3339)
		// The id stands for the folder: documents shown with it go on after a change of mode or media.
		if g := access.Grant; g != nil && g.Folder == grant.Folder && g.Identity == grant.Identity {
			grant.ID = g.ID
		}
		access = boardAccess{Grant: &grant}
	case "refuse":
		shown.Refused = true
	case "revoke":
		access.Grant = nil
	}
	return e.putBoardAccess(ctx, key, board, access)
}

// boardFileChange is an admitted change to the files of the board at key.
type boardFileChange struct {
	key  string
	done chan struct{}
}

// changeBoardFiles runs a change, one at a time for this agent. Only the check
// admit is under boardMu, not the work on the disk: a disk that hangs stops the
// agent's file changes, but no board.
func (e *Engine) changeBoardFiles(ctx context.Context, key string, admit, change func() error) error {
	e.boardMu.Lock()
	if e.boardFileTurn == nil {
		e.boardFileTurn = make(chan struct{}, 1)
	}
	turn := e.boardFileTurn
	e.boardMu.Unlock()
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-turn }()
	running := &boardFileChange{key, make(chan struct{})}
	e.boardMu.Lock()
	err := admit()
	if err == nil {
		e.boardFileChange = running
	}
	e.boardMu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		e.boardMu.Lock()
		e.boardFileChange = nil
		e.boardMu.Unlock()
		close(running.done)
	}()
	return change()
}

// awaitBoardFileChange waits for a change of the board at key that was admitted
// before the caller ended its access or replaced its document. Later ones are refused.
func (e *Engine) awaitBoardFileChange(ctx context.Context, key string) error {
	e.boardMu.Lock()
	running := e.boardFileChange
	e.boardMu.Unlock()
	if running == nil || running.key != key {
		return nil
	}
	select {
	case <-running.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
	for other, r := range e.boardFileRates { // a full allowance needs no record
		if r.left+now.Sub(r.at).Seconds()*boardFileRate >= boardFileBurst {
			delete(e.boardFileRates, other)
		}
	}
	e.boardFileRates[key] = rate
	if !admitted {
		return &boardfiles.Error{Code: boardfiles.RateLimited, Message: "too many file calls; try again in a moment"}
	}
	return nil
}

// enterBoardFolder admits a call of the document at revision, shown with the
// grant grantID, that costs cost calls and that may allows under the grant. It
// opens the folder, which the caller closes. again repeats the check of revision
// and grant; its caller holds boardMu.
func (e *Engine) enterBoardFolder(ctx context.Context, key string, revision int64, grantID string, cost float64, may func(*boardFolder) error) (folder *boardfiles.Folder, again func() error, err error) {
	var grant *boardFolder
	again = func() (err error) {
		if grant, err = e.boardFilesGrant(ctx, key, revision, grantID); err != nil {
			return err
		}
		return may(grant)
	}
	e.boardMu.Lock()
	if err = e.admitBoardFiles(boardKey(key), cost); err == nil {
		err = again()
	}
	if errors.Is(err, errBoardTextOnly) {
		err = errors.Join(err, e.askForBoardMedia(ctx, key))
	}
	e.boardMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	policy, err := e.boardPolicy()
	if err != nil {
		return nil, nil, err
	}
	folder, err = policy.Open(grant.Folder, grant.Identity)
	return folder, again, err
}

// BoardFiles runs one SteadBoard.files call of the document at revision, shown
// with the grant grantID. Refusals are *boardfiles.Error.
func (e *Engine) BoardFiles(ctx context.Context, key string, revision int64, grantID, op string, raw json.RawMessage) (any, error) {
	var a struct {
		Path      string  `json:"path"`
		Text      *string `json:"text"`
		Version   string  `json:"version"`
		To        string  `json:"to"`
		Recursive bool    `json:"recursive"`
		Query     string  `json:"query"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, &boardfiles.Error{Code: boardfiles.Invalid, Message: "the arguments have a wrong type or name"}
	}
	if op == "write" && a.Text == nil {
		return nil, &boardfiles.Error{Code: boardfiles.Invalid, Message: "pass the text to write"} // not an empty file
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
	folder, admit, err := e.enterBoardFolder(ctx, key, revision, grantID, cost, func(grant *boardFolder) error {
		if change && grant.Mode != boardModeReadWrite {
			return errBoardReadOnly
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	commit := func(change func() error) error { return e.changeBoardFiles(ctx, key, admit, change) }
	var out any
	switch op {
	case "list":
		out, err = folder.List(ctx, a.Path, a.Recursive)
	case "read":
		out, err = folder.Read(a.Path)
	case "search":
		out, err = folder.Search(ctx, a.Query)
	case "write":
		out, err = folder.Write(a.Path, *a.Text, a.Version, commit)
	case "create":
		out, err = folder.Create(a.Path, deref(a.Text), commit)
	case "rename":
		out, err = folder.Rename(a.Path, a.To, a.Version, commit)
	case "remove":
		out, err = folder.Remove(a.Path, a.Version, commit)
	}
	if err == nil && !change {
		e.boardMu.Lock()
		err = admit()
		e.boardMu.Unlock()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// askForBoardMedia puts the question whether a board with access to text files may
// use media too above the board, where the owner sees it, when the board tries to.
// A request that waits or was refused stays: board code cannot press the owner. The
// caller holds boardMu.
func (e *Engine) askForBoardMedia(ctx context.Context, key string) error {
	board, err := e.readBoard(ctx, key)
	if err != nil {
		return err
	}
	access, err := decodeBoardAccess(board.Files)
	if err != nil || access.Request != nil || access.Grant == nil {
		return err
	}
	request := *access.Grant
	request.ID, request.Media, request.Reason, request.At = rand.Text(), true, "", time.Now().UTC().Format(time.RFC3339)
	access.Request = &request
	return e.putBoardAccess(ctx, key, board, access)
}

// BoardMedia reads one piece of a picture, video or audio file, as
// boardfiles.Folder.ReadMedia does, for the document at revision, shown with the
// grant grantID. Each piece is checked like a call of its own, so a transfer ends
// with the grant or the document it began with. Refusals are *boardfiles.Error.
func (e *Engine) BoardMedia(ctx context.Context, key string, revision int64, grantID, path string, offset int64, version string) (boardfiles.Media, error) {
	cost := 1.0
	if offset > 0 {
		cost = 0 // one call, however large the file is
	}
	folder, admit, err := e.enterBoardFolder(ctx, key, revision, grantID, cost, func(grant *boardFolder) error {
		if !grant.Media {
			return errBoardTextOnly
		}
		return nil
	})
	if err != nil {
		return boardfiles.Media{}, err
	}
	defer folder.Close()
	media, err := folder.ReadMedia(path, offset, version)
	if err == nil {
		e.boardMu.Lock()
		err = admit()
		e.boardMu.Unlock()
	}
	if err != nil {
		return boardfiles.Media{}, err
	}
	return media, nil
}

// CreateBoardPicture stores size bytes of body as a new picture at path.
func (e *Engine) CreateBoardPicture(ctx context.Context, key string, revision int64, grantID, path string, size int64, body io.Reader) (boardfiles.Saved, error) {
	var none boardfiles.Saved
	folder, admit, err := e.enterBoardFolder(ctx, key, revision, grantID, 1, func(grant *boardFolder) error {
		if !grant.Media {
			return errBoardTextOnly
		}
		if grant.Mode != boardModeReadWrite {
			return errBoardReadOnly
		}
		return nil
	})
	if err != nil {
		return none, err
	}
	defer folder.Close()
	if err = boardfiles.CheckNewPicture(path, size); err != nil {
		return none, err
	}
	data, err := io.ReadAll(io.LimitReader(body, size+1))
	if err != nil || int64(len(data)) != size {
		return none, &boardfiles.Error{Code: boardfiles.Unavailable, Message: "the picture did not arrive whole; try again"}
	}
	return folder.CreatePicture(path, data, func(change func() error) error { return e.changeBoardFiles(ctx, key, admit, change) })
}
