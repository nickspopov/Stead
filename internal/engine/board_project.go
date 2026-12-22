package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
)

// A named global board is the project directory boards/<slug>/ in BoardHome:
// board.json holds the editable content but the HTML, which is index.html, so an
// agent can edit either file and the next read shows it. Other files there are
// never touched. Revision, action owner, updated_at and the digest of the content
// they belong to are managed in the board's SQLite row (boardMeta), so no file
// edit can reuse a revision. Access goes through an os.Root at BoardHome, so a
// symlink cannot lead outside it.

// boardFile is board.json; Sources stays here and never reaches clients.
type boardFile struct {
	Title    string          `json:"title,omitempty"`
	Template string          `json:"template,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Sources  json.RawMessage `json:"sources,omitempty"`
}

type boardMeta struct {
	Revision       int64  `json:"revision"`
	Digest         string `json:"digest,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// boardDigest identifies project content; a project without board.json has none.
func boardDigest(raw, html []byte) string {
	if raw == nil {
		return ""
	}
	sum := sha256.Sum256(append(append(append([]byte{}, raw...), 0), html...))
	return hex.EncodeToString(sum[:])
}

func (e *Engine) readBoardMeta(ctx context.Context, key string) (boardMeta, error) {
	var meta boardMeta
	raw, err := e.Store.GetState(ctx, boardKey(key))
	if err != nil || raw == nil {
		return meta, err
	}
	return meta, json.Unmarshal(raw, &meta)
}

func (e *Engine) openBoardHome() (*os.Root, error) {
	if e.Config.BoardHome == "" {
		return nil, errors.New("named boards need an agent home")
	}
	return os.OpenRoot(e.Config.BoardHome)
}

// readBoardProject reads a named board and its source spec; the caller holds
// boardMu. Content that differs from the stored digest is a new revision.
func (e *Engine) readBoardProject(ctx context.Context, slug string) (Board, json.RawMessage, error) {
	key := boardNamedPrefix + slug
	board := Board{Scope: key, Name: slug}
	meta, err := e.readBoardMeta(ctx, key)
	if err != nil {
		return board, nil, err
	}
	raw, file, html, err := e.readBoardFiles(slug)
	if err != nil {
		return board, nil, err
	}
	if digest := boardDigest(raw, html); digest != meta.Digest {
		meta.Revision++
		meta.Digest = digest
		meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		value, err := json.Marshal(meta)
		if err == nil {
			values := map[string]json.RawMessage{boardKey(key): value}
			if raw == nil {
				values[boardKey(key)+"/files"] = json.RawMessage(`null`) // deleted: its file access ends
			}
			err = e.Store.PutStates(ctx, values)
		}
		if err != nil {
			return board, nil, err
		}
		e.observe(Event{Kind: EventBoardChanged, Status: key})
	}
	sources := file.Sources
	if string(sources) == "null" {
		sources = nil
	}
	board.Title, board.Template, board.Data, board.HTML, board.Live = file.Title, file.Template, file.Data, string(html), len(sources) > 0
	board.Revision, board.ConversationID, board.UpdatedAt = meta.Revision, meta.ConversationID, meta.UpdatedAt
	return board, sources, nil
}

// readBoardFiles returns board.json (nil when absent), its content and the HTML of an html board.
func (e *Engine) readBoardFiles(slug string) (raw []byte, file boardFile, html []byte, err error) {
	root, err := e.openBoardHome()
	if err != nil {
		return nil, file, nil, err
	}
	defer root.Close()
	dir := path.Join("boards", slug)
	raw, err = readBoardBytes(root, path.Join(dir, "board.json"), MaxBoardBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, file, nil, nil
	}
	if err != nil {
		return nil, file, nil, err
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		return nil, file, nil, fmt.Errorf("%w: %s/board.json: %v", ErrBoardInvalid, dir, err)
	}
	if file.Template == "" {
		html, err = readBoardBytes(root, path.Join(dir, "index.html"), MaxBoardBytes-len(raw))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	return raw, file, html, err
}

// boardProjectIdentity returns the identity of a named board's directory, ""
// for any other board and for a missing one.
func (e *Engine) boardProjectIdentity(slug string) string {
	if slug == "" {
		return ""
	}
	path := filepath.Join(e.Config.BoardHome, "boards", slug)
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	identity, _ := boardfiles.Identity(path, info)
	return identity
}

// boardProjectGone reports whether a named board has no board.json, so that
// writing it makes another board.
func (e *Engine) boardProjectGone(slug string) bool {
	_, err := os.Lstat(filepath.Join(e.Config.BoardHome, "boards", slug, "board.json"))
	return errors.Is(err, fs.ErrNotExist)
}

// readBoardBytes reads a regular file of at most limit bytes.
func readBoardBytes(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, fmt.Errorf("%w: %s must be a file of at most %d bytes", ErrBoardInvalid, name, limit)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err == nil && len(data) > limit {
		err = fmt.Errorf("%w: %s exceeds %d bytes", ErrBoardInvalid, name, limit)
	}
	return data, err
}

// writeBoardProject stores a named board revision and returns its meta row. It
// checks the read bound before touching a file, so an oversized board leaves the
// project as it was.
func (e *Engine) writeBoardProject(board Board, sources json.RawMessage) (json.RawMessage, error) {
	raw, err := marshalBoard(boardFile{Title: board.Title, Template: board.Template, Data: board.Data, Sources: sources})
	if err != nil {
		return nil, err
	}
	html := []byte(board.HTML)
	if len(raw)+len(html) > MaxBoardBytes {
		return nil, fmt.Errorf("%w: board exceeds %d bytes as stored", ErrBoardInvalid, MaxBoardBytes)
	}
	root, err := e.openBoardHome()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir := path.Join("boards", board.Name)
	if err = root.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err = writeBoardFile(root, path.Join(dir, "board.json"), raw); err != nil {
		return nil, err
	}
	index := path.Join(dir, "index.html")
	if len(html) > 0 {
		err = writeBoardFile(root, index, html)
	} else if err = root.Remove(index); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(boardMeta{Revision: board.Revision, Digest: boardDigest(raw, html), ConversationID: board.ConversationID, UpdatedAt: board.UpdatedAt})
}

// writeBoardFile replaces name atomically, so a reader never sees half a file.
func writeBoardFile(root *os.Root, name string, data []byte) error {
	tmp := path.Join(path.Dir(name), fmt.Sprintf(".board-%d.tmp", time.Now().UnixNano()))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// boardProjects returns the slugs of the board directories in name order; none without an agent home.
func (e *Engine) boardProjects() ([]string, error) {
	if e.Config.BoardHome == "" {
		return nil, nil
	}
	root, err := e.openBoardHome()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open("boards")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, entry := range entries {
		if entry.IsDir() && boardSlug(entry.Name()) {
			slugs = append(slugs, entry.Name())
		}
	}
	sort.Strings(slugs)
	return slugs, nil
}
