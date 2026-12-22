// Package boardfiles gives a board the text and media files of one folder its
// owner granted. It checks the folder and confines every path to it; who may call it,
// for which board and in which mode is decided by internal/engine.
package boardfiles

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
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
	NotMedia    = "not_media"
	TextOnly    = "text_only"
	RateLimited = "rate_limited"
	Unavailable = "unavailable"
)

// Error is a refusal a board can act on. Message never names the folder.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Code + ": " + e.Message }

var (
	errNotFound = &Error{NotFound, "there is no such file or folder"}
	errSymlink  = &Error{Invalid, "this is a symlink, or is inside one; a board cannot use symlinks"}
)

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
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return &Error{Unavailable, "this disk cannot make sure that a new name overwrites nothing"}
	}
	return &Error{Unavailable, "the file or folder cannot be used right now"}
}

// Policy names what is never granted: Home itself and what contains it, and
// every Protected directory (Stead's own homes), its content and what contains it.
type Policy struct {
	Home      string
	Protected []string
}

// Resolve returns the canonical path and the identity of a folder that may be granted.
func (p Policy) Resolve(folder string) (path, identity string, err error) {
	if !filepath.IsAbs(folder) {
		return "", "", errors.New("folder must be an absolute path")
	}
	if path, err = filepath.EvalSymlinks(folder); err != nil {
		return "", "", errors.New("folder does not exist or cannot be read")
	}
	info, err := p.check(path)
	if err != nil {
		return "", "", err
	}
	identity, err = Identity(path, info)
	return path, identity, err
}

// Identity tells a folder from another one that has its path later: by its
// inode and when it was made. The device is left out where the time is known,
// because its number can change when the computer restarts.
func Identity(path string, info fs.FileInfo) (string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("the folder cannot be identified")
	}
	made, err := birth(path, stat)
	if err != nil {
		return "", errors.New("the folder cannot be identified")
	}
	return fmt.Sprintf("%d/%s", stat.Ino, made), nil
}

// check returns a canonical folder that may be granted. It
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
	if strings.Contains(path+"/", " /") || strings.Contains(path, "/ ") {
		return nil, errors.New("a folder name in the path starts or ends with a space, which the owner could not see")
	}
	// macOS shows the disk with every home a second time under /System/Volumes.
	if system, err := os.Stat("/System"); err == nil && within(path, system) {
		return nil, errors.New("a system folder cannot be granted")
	}
	if p.Home == "" || filepath.Dir(path) == path || contains(path, info, p.Home) {
		return nil, errors.New("the home directory, or a folder that contains it, cannot be granted")
	}
	for _, protected := range p.Protected {
		if contains(path, info, protected) {
			return nil, errors.New("a folder that contains Stead's own data cannot be granted")
		}
		if home, err := os.Stat(protected); err == nil && within(path, home) {
			return nil, errors.New("Stead's own data cannot be granted")
		}
	}
	return info, nil
}

// contains reports whether the folder at path is target or holds it, also when
// target is reached there by another way than its own path, as in a bind mount.
func contains(path string, info fs.FileInfo, target string) bool {
	if within(target, info) {
		return true
	}
	goal, err := os.Stat(target)
	if err != nil {
		return false
	}
	for rest := strings.Trim(target, "/"); rest != ""; _, rest, _ = strings.Cut(rest, "/") {
		if found, err := os.Stat(filepath.Join(path, rest)); err == nil && os.SameFile(found, goal) {
			return true
		}
	}
	return false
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
	policy    Policy
	path      string
	identity  string
	protected []fs.FileInfo
}

// Open opens a folder that Resolve returned earlier, if it is still that folder.
func (p Policy) Open(path, identity string) (*Folder, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errGone
	}
	f := &Folder{root: root, policy: p, path: path, identity: identity}
	if err = f.verify(); err != nil {
		root.Close()
		return nil, err
	}
	for _, path := range append([]string{p.Home}, p.Protected...) { // a mount can bring them here
		if info, err := os.Stat(path); err == nil {
			f.protected = append(f.protected, info)
		}
	}
	return f, nil
}

var errGone = &Error{Unavailable, "the granted folder is missing, was replaced or can no longer be used; the agent can ask for access again"}

// verify checks that the open folder is the granted one and still at its path.
func (f *Folder) verify() error {
	opened, err := f.root.Stat(".")
	if err != nil {
		return errGone
	}
	path, err := filepath.EvalSymlinks(f.path)
	if err != nil || path != f.path {
		return errGone
	}
	checked, err := f.policy.check(path)
	if err != nil || !os.SameFile(opened, checked) {
		return errGone
	}
	if identity, err := Identity(path, checked); err != nil || identity != f.identity {
		return errGone
	}
	return nil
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
		if part == "" || part == "." || part == ".." {
			return nil, &Error{Invalid, "use a path relative to the folder, like notes/today.md, without . or .."}
		}
		if !visible(part) {
			return nil, &Error{Invalid, "a board cannot use hidden files and folders, whose names start with a dot, or names with control characters"}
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
	if seen.Mode()&fs.ModeSymlink != 0 {
		return nil, errSymlink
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
