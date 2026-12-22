package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/boardsource"
)

// boardMu protects the manager lifetime and binds reads to a document revision.
type boardDataRuntime struct {
	manager *boardsource.Manager
	closed  bool
}

func (e *Engine) closeBoardData() {
	e.boardMu.Lock()
	e.boardData.closed = true
	m := e.boardData.manager
	e.boardMu.Unlock()
	if m != nil {
		m.Close()
	}
}

func (e *Engine) boardManager() *boardsource.Manager {
	if e.boardData.manager == nil {
		m := boardsource.New(e.Store, e.Config.Python)
		m.Env = append(append([]string{}, kernelEnvironment(e.Config)...), "STEAD_HOME="+e.Config.BoardHome)
		e.boardData.manager = m
	}
	return e.boardData.manager
}

func (e *Engine) forgetBoardSources(ctx context.Context, key string) error {
	if e.boardData.closed {
		return errors.New("board data closed")
	}
	return e.boardManager().Forget(ctx, boardKey(key)+"/")
}

type boardPush struct {
	Revision  int64           `json:"revision"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt string          `json:"updated_at"`
}

// publishedData returns the last board.publish on the board at key, or a zero
// boardPush. It applies only while its Revision is the board's.
func (e *Engine) publishedData(ctx context.Context, key string) (push boardPush, err error) {
	raw, err := e.Store.GetState(ctx, boardKey(key)+"/push")
	if err == nil && raw != nil {
		err = json.Unmarshal(raw, &push)
	}
	return push, err
}

func (e *Engine) boardDataCall(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	root, child, err := e.boardRoot(ctx, id)
	if err != nil {
		return nil, err
	}
	if method == "board.source.list" {
		return e.listSources()
	}
	if child {
		return nil, fmt.Errorf("%s: subagents may only read boards", method)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	switch method {
	case "board.source.create":
		return e.createSource(raw)
	case "board.publish":
	default:
		return nil, fmt.Errorf("unknown capability %q", method)
	}
	var a struct {
		Scope    string          `json:"scope"`
		Name     string          `json:"name"`
		Revision *int64          `json:"revision"`
		Data     json.RawMessage `json:"data"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	if len(a.Data) == 0 || len(a.Data) > boardsource.MaxOutput {
		return nil, errors.New("board.publish requires data up to 256 KiB")
	}
	key := root
	switch {
	case a.Name != "" && (a.Scope == "" || a.Scope == BoardScopeGlobal) && boardSlug(a.Name):
		key = boardNamedPrefix + a.Name
	case a.Name != "":
		return nil, ErrBoardInvalid
	case a.Scope == BoardScopeGlobal:
		key = ""
	case a.Scope != "" && a.Scope != boardScopeConv:
		return nil, ErrBoardInvalid
	}
	b, err := e.readBoard(ctx, key)
	if err != nil {
		return nil, err
	}
	if !boardHasContent(b) {
		return nil, ErrBoardNotFound
	}
	if a.Revision != nil && b.Revision != *a.Revision {
		return nil, ErrBoardConflict
	}
	if b.Live {
		return nil, errors.New("cannot publish to a pull board")
	}
	push := boardPush{b.Revision, a.Data, time.Now().UTC().Format(time.RFC3339Nano)}
	value, err := marshalBoard(push)
	if err != nil {
		return nil, err
	}
	if err = e.Store.PutState(ctx, boardKey(key)+"/push", value); err != nil {
		return nil, err
	}
	var conversation string
	if b.Scope == boardScopeConv {
		conversation = root
	}
	e.observe(Event{Kind: EventBoardChanged, ConversationID: conversation, Status: b.Scope})
	return json.Marshal(map[string]any{"revision": b.Revision, "updated_at": push.UpdatedAt})
}

type sourceStatus struct {
	UpdatedAt string `json:"updated_at,omitempty"`
	Error     string `json:"error,omitempty"`
	Running   bool   `json:"running,omitempty"`
}

type boardSnapshot struct {
	Data    json.RawMessage         `json:"data,omitempty"`
	Version string                  `json:"version"`
	Sources map[string]sourceStatus `json:"sources"`
}

func (s boardSnapshot) encode() (json.RawMessage, error) {
	if len(s.Data) > 0 {
		s.Version = fmt.Sprintf("%x", sha256.Sum256(s.Data))
	}
	return json.Marshal(s)
}

// BoardData is a visible client's demand signal. It never waits for a source
// process; results from each alias arrive independently on subsequent reads.
func (e *Engine) BoardData(ctx context.Context, key string, revision int64, force bool) (json.RawMessage, error) {
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	if e.boardData.closed {
		return nil, errors.New("board data closed")
	}
	b, raw, err := e.currentBoardWithSources(ctx, key, revision)
	if err != nil {
		return nil, err
	}
	out := boardSnapshot{Sources: map[string]sourceStatus{}}
	if !b.Live {
		push, err := e.publishedData(ctx, key)
		if err != nil {
			return nil, err
		}
		if push.Revision == revision {
			out.Data = push.Data
			out.Sources["$"] = sourceStatus{UpdatedAt: push.UpdatedAt}
		}
		return out.encode()
	}
	refs, err := parseSubscriptions(raw)
	if err != nil {
		return nil, err
	}
	manager := e.boardManager()
	dir := e.Config.BoardHome
	if name, ok := strings.CutPrefix(key, boardNamedPrefix); ok {
		dir = filepath.Join(dir, "boards", name)
	}
	values := map[string]json.RawMessage{}
	shared := map[string]boardsource.Snapshot{}
	for alias, ref := range refs {
		name, spec, err := e.resolveSource(ref, dir)
		if err != nil {
			out.Sources[alias] = sourceStatus{Error: "Invalid or unavailable source definition"}
			continue
		}
		cacheKey := "named/" + name
		if name == "" {
			cacheKey = boardKey(key) + "/" + alias
			spec.Generation = strconv.FormatInt(revision, 10)
		}
		snap, ok := shared[cacheKey]
		if !ok {
			snap, err = manager.Get(ctx, cacheKey, spec, force)
			if err != nil {
				return nil, err
			}
			shared[cacheKey] = snap
		}
		out.Sources[alias] = sourceStatus{snap.UpdatedAt, snap.Error, snap.Running}
		if snap.Data != nil {
			values[alias] = snap.Data
		}
	}
	if _, direct := refs["$"]; direct {
		out.Data = values["$"]
	} else if len(values) > 0 {
		out.Data, err = json.Marshal(values)
		if err != nil {
			return nil, err
		}
	}
	return out.encode()
}
