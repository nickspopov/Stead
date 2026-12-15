package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/boardsource"
)

func init() {
	registerCapabilities(
		Capability{"board.source.create", "Create a shared pull source under the agent home's sources/<name>/source.json. Trusted executable code, not sandboxed: use read-only commands only, no secrets in output. Runs there as the owner when a subscribed board is viewed. Print one JSON value (256 KiB max). Edit source.json to change it. Root conversations only.", map[string]string{"name": "unique lower-case slug", "command": "argv array or use python", "python": "inline Python code or use command", "refresh": "interval seconds (default 5; 0 manual)", "timeout": "seconds (default 10)"}},
		Capability{"board.source.list", "List shared source names in this agent home.", nil},
		Capability{"board.publish", "Replace data on a board without changing its document, revision or UI state. Root conversations only. Cannot publish to pull boards. Pass revision for delayed writes to avoid overwriting a replacement.", map[string]string{"scope": "conversation (default) or global", "name": "named global board", "revision": "expected document revision", "data": "JSON value up to 256 KiB"}},
	)
}

type sourceDefinition struct {
	Command []string `json:"command,omitempty"`
	Python  string   `json:"python,omitempty"`
	Refresh *int     `json:"refresh,omitempty"`
	Timeout *int     `json:"timeout,omitempty"`
}

func (d sourceDefinition) spec(dir string) (boardsource.Spec, error) {
	s := boardsource.Spec{Command: d.Command, Python: d.Python, Dir: dir, Refresh: 5}
	if d.Refresh != nil {
		s.Refresh = *d.Refresh
	}
	if d.Timeout != nil {
		s.Timeout = *d.Timeout
	}
	return s, s.Validate()
}

const maxSourceDefinition = 96 << 10

func (e *Engine) sourceDirectory(name string) (string, error) {
	if !boardSlug(name) || !filepath.IsAbs(e.Config.BoardHome) {
		return "", errors.New("invalid source name or missing agent home")
	}
	dir := e.Config.BoardHome
	for _, part := range []string{"sources", name} {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err == nil && !info.IsDir() {
			return "", errors.New("expected a source directory, not a file or symlink")
		}
	}
	return dir, nil
}

func (e *Engine) createSource(raw json.RawMessage) (json.RawMessage, error) {
	var args struct {
		Name string `json:"name"`
		sourceDefinition
	}
	if err := strictHarnessJSON(raw, &args); err != nil {
		return nil, argumentError{err}
	}
	dir, err := e.sourceDirectory(args.Name)
	if err != nil {
		return nil, err
	}
	if _, err = args.spec(dir); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(args.sourceDefinition, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b) > maxSourceDefinition {
		return nil, errors.New("source definition exceeds 96 KiB")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "source.json")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	return json.Marshal(map[string]string{"name": args.Name, "path": path})
}

func (e *Engine) listSources() (json.RawMessage, error) {
	if !filepath.IsAbs(e.Config.BoardHome) {
		return nil, errors.New("missing agent home")
	}
	entries, err := os.ReadDir(filepath.Join(e.Config.BoardHome, "sources"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir, err := e.sourceDirectory(entry.Name())
		if err != nil {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(dir, "source.json")); err == nil && fi.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return json.Marshal(names)
}

func (e *Engine) namedSource(name string) (boardsource.Spec, error) {
	var def sourceDefinition
	dir, err := e.sourceDirectory(name)
	if err != nil {
		return boardsource.Spec{}, err
	}
	path := filepath.Join(dir, "source.json")
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return boardsource.Spec{}, errors.New("source.json missing or not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return boardsource.Spec{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSourceDefinition+1))
	if err != nil {
		return boardsource.Spec{}, err
	}
	if len(raw) > maxSourceDefinition {
		return boardsource.Spec{}, errors.New("source definition exceeds 96 KiB")
	}
	if err := strictHarnessJSON(raw, &def); err != nil {
		return boardsource.Spec{}, errors.New("invalid source.json")
	}
	return def.spec(dir)
}

type subscriptions map[string]json.RawMessage

func parseSubscriptions(raw json.RawMessage) (subscriptions, error) {
	var refs subscriptions
	if err := json.Unmarshal(raw, &refs); err != nil || len(refs) == 0 || len(refs) > 16 {
		return nil, fmt.Errorf("%w: expected an object with 1 to 16 board sources", ErrBoardInvalid)
	}
	for alias := range refs {
		if !boardSlug(alias) && !(alias == "$" && len(refs) == 1) {
			return nil, fmt.Errorf("%w: source aliases must be lower-case slugs", ErrBoardInvalid)
		}
	}
	return refs, nil
}

func (e *Engine) prepareBoardSources(source, sources, data json.RawMessage) (json.RawMessage, error) {
	if len(source) == 0 && len(sources) == 0 {
		return nil, nil
	}
	if len(data) > 0 || len(source) > 0 && len(sources) > 0 {
		return nil, errors.New("choose only one of data, source or sources")
	}
	refs := subscriptions{"$": source}
	if len(sources) > 0 {
		var err error
		refs, err = parseSubscriptions(sources)
		if err != nil {
			return nil, err
		}
	}
	for alias, ref := range refs {
		if _, _, err := e.resolveSource(ref, e.Config.BoardHome); err != nil {
			return nil, fmt.Errorf("source %s: %w", alias, err)
		}
	}
	return json.Marshal(refs)
}

func (e *Engine) resolveSource(ref json.RawMessage, dir string) (string, boardsource.Spec, error) {
	var name string
	if json.Unmarshal(ref, &name) == nil {
		s, err := e.namedSource(name)
		return name, s, err
	}
	var def sourceDefinition
	if len(ref) > maxSourceDefinition {
		return "", boardsource.Spec{}, errors.New("inline source exceeds 96 KiB")
	}
	if err := strictHarnessJSON(ref, &def); err != nil {
		return "", boardsource.Spec{}, err
	}
	s, err := def.spec(dir)
	return "", s, err
}
