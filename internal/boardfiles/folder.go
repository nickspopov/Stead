// Package boardfiles gives a board the UTF-8 text files of one folder its owner
// granted. It checks the folder and confines every path to it; who may call it,
// for which board and in which mode is decided by internal/engine.
package boardfiles

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Codes of Error, stable for board code.
const (
	NoAccess    = "no_access"
	ReadOnly    = "read_only"
	Stale       = "stale"
	Invalid     = "invalid"
	NotFound    = "not_found"
	Exists      = "exists"
	Conflict    = "conflict"
	TooLarge    = "too_large"
	NotText     = "not_text"
	RateLimited = "rate_limited"
	Unavailable = "unavailable"
)

// Error is a refusal a board can act on. Message never names the folder.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Code + ": " + e.Message }

var errNotFound = &Error{NotFound, "there is no such file or folder"}

// boardError keeps an Error and gives any other failure a code without its
// text, which can contain the absolute folder.
func boardError(err error) error {
	var known *Error
	switch {
	case err == nil, errors.As(err, &known), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return errNotFound
	case errors.Is(err, fs.ErrExist):
		return &Error{Exists, "a file or folder with this name exists"}
	case errors.Is(err, fs.ErrPermission):
		return &Error{Unavailable, "the system does not permit this"}
	}
	return &Error{Unavailable, "the file or folder cannot be used right now"}
}

// Policy names what is never granted: Home itself and what contains it, and
// every Protected directory (Stead's own homes), its content and what contains it.
type Policy struct {
	Home      string
	Protected []string
}

// Resolve returns the canonical path of a folder that may be granted.
func (p Policy) Resolve(folder string) (string, error) {
	if !filepath.IsAbs(folder) {
		return "", errors.New("folder must be an absolute path")
	}
	path, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return "", errors.New("folder does not exist or cannot be read")
	}
	_, err = p.check(path)
	return path, err
}

// check returns the identity of a canonical folder that may be granted. It
// compares directories by identity, not by name: a name has other spellings on
// a file system that ignores letter case.
func (p Policy) check(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, errors.New("folder does not exist or is not a folder")
	}
	for _, name := range strings.Split(strings.Trim(path, "/"), "/") {
		if name != "" && !visible(name) {
			return nil, errors.New("a hidden folder, or one inside a hidden folder, cannot be granted")
		}
	}
	if strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return nil, errors.New("the folder's path has characters that cannot be shown to the owner")
	}
	if p.Home == "" || filepath.Dir(path) == path || within(p.Home, info) {
		return nil, errors.New("the home directory, or a folder that contains it, cannot be granted")
	}
	for _, protected := range p.Protected {
		if within(protected, info) {
			return nil, errors.New("a folder that contains Stead's own data cannot be granted")
		}
		if home, err := os.Stat(protected); err == nil && within(path, home) {
			return nil, errors.New("Stead's own data cannot be granted")
		}
	}
	return info, nil
}

// within reports whether path is dir or below it.
func within(path string, dir fs.FileInfo) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, dir) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// visible reports whether a file name can be listed and used. Names starting
// with a dot are hidden; HFS+ ignores invisible characters before the dot.
func visible(name string) bool {
	shown := strings.TrimLeftFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) })
	return shown != "" && shown[0] != '.' && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// Folder is an open granted folder. Close it after the call it serves.
type Folder struct {
	root      *os.Root
	protected []fs.FileInfo
}

// Open opens a folder that Resolve returned earlier, if it is still that folder.
func (p Policy) Open(folder string) (*Folder, error) {
	gone := &Error{Unavailable, "the granted folder is missing or can no longer be used"}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, gone
	}
	opened, err := root.Stat(".")
	if err == nil {
		var path string
		if path, err = filepath.EvalSymlinks(folder); err == nil && path != folder {
			err = gone
		}
	}
	if err == nil {
		var checked fs.FileInfo
		if checked, err = p.check(folder); err == nil && !os.SameFile(opened, checked) {
			err = gone
		}
	}
	if err != nil {
		root.Close()
		return nil, gone
	}
	f := &Folder{root: root}
	for _, path := range p.Protected {
		if info, err := os.Stat(path); err == nil {
			f.protected = append(f.protected, info)
		}
	}
	return f, nil
}

func (f *Folder) Close() error { return f.root.Close() }

// split checks a relative path from a board and returns its components.
func split(path string) ([]string, error) {
	if len(path) > maxPathBytes {
		return nil, &Error{Invalid, "the path is too long"}
	}
	parts := strings.Split(path, "/")
	if len(parts) > maxDepth {
		return nil, &Error{Invalid, "the path has too many folders"}
	}
	for _, part := range parts {
		if !visible(part) {
			return nil, &Error{Invalid, "use a path inside the folder, like notes/today.md; hidden names and .. are not available"}
		}
	}
	return parts, nil
}

// enter opens the folder name in at. It never follows a symlink: what it opened
// must be the directory it saw. The caller closes the result.
func (f *Folder) enter(at *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := at.Mkdir(name, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	seen, err := at.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !f.usable(seen) || !seen.IsDir() {
		return nil, errNotFound
	}
	next, err := at.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if opened, err := next.Stat("."); err != nil || !os.SameFile(seen, opened) {
		next.Close()
		return nil, errNotFound
	}
	return next, nil
}

// usable reports whether an entry is a regular file or a folder that is not Stead's.
func (f *Folder) usable(info fs.FileInfo) bool {
	for _, protected := range f.protected {
		if os.SameFile(info, protected) {
			return false
		}
	}
	return info.IsDir() || info.Mode().IsRegular()
}

// folder opens the folder at parts, each one with enter. The caller closes it.
func (f *Folder) folder(parts []string, create bool) (*os.Root, error) {
	at, err := f.root.OpenRoot(".")
	for _, part := range parts {
		if err != nil {
			return nil, err
		}
		parent := at
		at, err = f.enter(parent, part, create)
		parent.Close()
	}
	return at, err
}
