package boardfiles

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/memory"
)

const (
	MaxFileBytes   = 1 << 20
	maxPathBytes   = 1024
	maxDepth       = 32
	maxListEntries = 2000
	maxScanEntries = 10000 // of one list or search, hidden ones included
	maxSearchBytes = 64 << 20
	maxSearchTime  = 5 * time.Second
)

// Commit runs a change once the caller has checked, for the last time, that the
// board may still make it; nothing can take that right away while it runs.
type Commit func(change func() error) error

type Entry struct {
	Path     string `json:"path"`
	Type     string `json:"type"` // file or folder
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

type Listing struct {
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated"`
}

type File struct {
	Path string `json:"path"`
	Text string `json:"text"`
	// Version identifies the content; a change passes it back.
	Version string `json:"version"`
}

// Saved is a file after a change.
type Saved struct {
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
}

type Line struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

type Match struct {
	Path      string   `json:"path"`
	Terms     []string `json:"terms"`
	Lines     []Line   `json:"lines"`
	MoreLines int      `json:"moreLines"`
}

type Matches struct {
	Matches   []Match `json:"matches"`
	MoreFiles int     `json:"moreFiles"`
	Truncated bool    `json:"truncated"`
}

func version(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func checkText(data []byte) error {
	if len(data) > MaxFileBytes {
		return &Error{TooLarge, "a file can have at most 1 MiB"}
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return &Error{NotText, "the file is not UTF-8 text"}
	}
	return nil
}

// load reads the text file name in dir.
func (f *Folder) load(dir *os.Root, name string) ([]byte, fs.FileInfo, error) {
	seen, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !seen.Mode().IsRegular() {
		return nil, nil, errNotFound
	}
	// Not blocking, in case a pipe took the place of the file that Lstat saw.
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(seen, info) {
		return nil, nil, errNotFound
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxFileBytes+1))
	if err == nil {
		err = checkText(data)
	}
	return data, info, err
}

// at runs do with the folder that holds path and the file's name in it.
func (f *Folder) at(path string, create bool, do func(dir *os.Root, name string) error) error {
	parts, err := split(path)
	if err != nil {
		return err
	}
	last := len(parts) - 1
	dir, err := f.folder(parts[:last], create)
	if err != nil {
		return err
	}
	defer dir.Close()
	return do(dir, parts[last])
}

// expect runs do if the file at path still has the version its caller read.
func (f *Folder) expect(path, want string, do func(dir *os.Root, name string, info fs.FileInfo) error) error {
	return f.at(path, false, func(dir *os.Root, name string) error {
		data, info, err := f.load(dir, name)
		if err != nil {
			return err
		}
		if version(data) != want {
			return &Error{Conflict, "the file changed since it was read"}
		}
		return do(dir, name, info)
	})
}

// change is expect inside commit. The first pass reads a slow file, for example
// from a network disk, before commit makes others wait.
func (f *Folder) change(path, want string, commit Commit, do func(dir *os.Root, name string, info fs.FileInfo) error) error {
	if want == "" {
		return &Error{Invalid, "pass the version that read returned"}
	}
	if err := f.expect(path, want, func(*os.Root, string, fs.FileInfo) error { return nil }); err != nil {
		return err
	}
	return commit(func() error { return f.expect(path, want, do) })
}

func (f *Folder) Read(path string) (File, error) {
	var out File
	err := f.at(path, false, func(dir *os.Root, name string) error {
		data, _, err := f.load(dir, name)
		out = File{path, string(data), version(data)}
		return err
	})
	if err != nil {
		return File{}, boardError(err)
	}
	return out, nil
}

// Write replaces the text of an existing file and keeps its permissions.
func (f *Folder) Write(path, text, want string, commit Commit) (Saved, error) {
	if err := checkText([]byte(text)); err != nil {
		return Saved{}, err
	}
	err := f.change(path, want, commit, func(dir *os.Root, name string, info fs.FileInfo) error {
		// A rename would replace a file that its permissions protect from writing.
		file, err := dir.OpenFile(name, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		file.Close()
		return replace(dir, name, text, info.Mode().Perm())
	})
	return Saved{path, version([]byte(text))}, boardError(err)
}

// replace puts text at name in one step.
func replace(dir *os.Root, name, text string, mode fs.FileMode) error {
	tmp := ".stead-" + rand.Text() + ".tmp"
	file, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = dir.Rename(tmp, name)
	}
	if err != nil {
		dir.Remove(tmp)
	}
	return err
}

// claim creates the empty file name, which must not exist, runs fill and
// removes the file again if that fails.
func claim(dir *os.Root, name string, fill func(info fs.FileInfo) error) error {
	file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err = errors.Join(err, file.Close()); err == nil {
		err = fill(info)
	}
	if err != nil {
		if now, statErr := dir.Lstat(name); statErr == nil && info != nil && os.SameFile(now, info) {
			dir.Remove(name)
		}
	}
	return err
}

// Create makes a new file, and the folders above it that are missing.
func (f *Folder) Create(path, text string, commit Commit) (Saved, error) {
	if err := checkText([]byte(text)); err != nil {
		return Saved{}, err
	}
	err := commit(func() error {
		return f.at(path, true, func(dir *os.Root, name string) error {
			return claim(dir, name, func(info fs.FileInfo) error {
				if text == "" {
					return nil
				}
				return replace(dir, name, text, info.Mode().Perm())
			})
		})
	})
	return Saved{path, version([]byte(text))}, boardError(err)
}

// Rename moves a file to a path that does not exist, and makes missing folders above it.
func (f *Folder) Rename(from, to, want string, commit Commit) (Saved, error) {
	if _, err := split(to); err != nil {
		return Saved{}, err
	}
	err := f.change(from, want, commit, func(_ *os.Root, _ string, info fs.FileInfo) error {
		return f.at(to, true, func(dir *os.Root, name string) error {
			move := func(fs.FileInfo) error { return f.root.Rename(from, to) }
			// A new spelling of the same name on a file system that ignores letter case.
			if now, err := dir.Lstat(name); err == nil && os.SameFile(now, info) && strings.EqualFold(from, to) {
				return move(nil)
			}
			return claim(dir, name, move)
		})
	})
	return Saved{to, want}, boardError(err)
}

func (f *Folder) Remove(path, want string, commit Commit) (Saved, error) {
	err := f.change(path, want, commit, func(dir *os.Root, name string, _ fs.FileInfo) error { return dir.Remove(name) })
	return Saved{Path: path}, boardError(err)
}

var errStop = errors.New("stop")

// walk visits the usable entries of the folder at path in name order, a folder
// before its content. It reports whether it left anything out.
func (f *Folder) walk(ctx context.Context, path string, recursive bool, visit func(dir *os.Root, path string, info fs.FileInfo) error) (truncated bool, err error) {
	var parts []string
	if path != "" {
		if parts, err = split(path); err != nil {
			return false, err
		}
	}
	top, err := f.folder(parts, false)
	if err != nil {
		return false, err
	}
	defer top.Close()
	left := maxScanEntries
	var scan func(dir *os.Root, parts []string) error
	scan = func(dir *os.Root, parts []string) error {
		file, err := dir.Open(".")
		if err != nil {
			return err
		}
		names, err := file.Readdirnames(left)
		file.Close()
		if err != nil && err != io.EOF {
			return err
		}
		if left -= len(names); left == 0 {
			truncated = true
		}
		slices.Sort(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			at := append(slices.Clone(parts), name)
			path := strings.Join(at, "/")
			if _, err := split(path); err != nil {
				truncated = truncated || visible(name)
				continue
			}
			info, err := dir.Lstat(name)
			if err != nil || !f.usable(info) {
				continue
			}
			if err := visit(dir, path, info); err != nil {
				return err
			}
			if !info.IsDir() || !recursive {
				continue
			}
			if left == 0 {
				continue
			}
			sub, err := f.enter(dir, name, false)
			if err == nil {
				err = scan(sub, at)
				sub.Close()
			}
			if errors.Is(err, errStop) || ctx.Err() != nil {
				return err
			}
			truncated = truncated || err != nil // a folder that cannot be read
		}
		return nil
	}
	if err = scan(top, parts); errors.Is(err, errStop) {
		return true, nil
	}
	return truncated, err
}

// List returns the files and folders in the folder at path, "" for the granted one.
func (f *Folder) List(ctx context.Context, path string, recursive bool) (Listing, error) {
	out := Listing{Entries: []Entry{}}
	var err error
	out.Truncated, err = f.walk(ctx, path, recursive, func(_ *os.Root, path string, info fs.FileInfo) error {
		if len(out.Entries) == maxListEntries {
			return errStop
		}
		entry := Entry{Path: path, Type: "file", Size: info.Size(), Modified: info.ModTime().UTC().Format(time.RFC3339)}
		if info.IsDir() {
			entry.Type, entry.Size = "folder", 0
		}
		out.Entries = append(out.Entries, entry)
		return nil
	})
	return out, boardError(err)
}

// Search finds the text files whose path or text has any term of query. Files
// that Read refuses are left out.
func (f *Folder) Search(ctx context.Context, query string) (Matches, error) {
	parsed, err := memory.ParseQuery(query)
	if err != nil {
		return Matches{}, &Error{Invalid, err.Error()}
	}
	out := Matches{Matches: []Match{}}
	var found []memory.Match
	read, end := int64(0), time.Now().Add(maxSearchTime)
	out.Truncated, err = f.walk(ctx, "", true, func(dir *os.Root, path string, info fs.FileInfo) error {
		if info.IsDir() || info.Size() > MaxFileBytes {
			return nil
		}
		if read += info.Size(); read > maxSearchBytes || time.Now().After(end) {
			return errStop
		}
		data, _, err := f.load(dir, path[strings.LastIndexByte(path, '/')+1:])
		if err != nil {
			return nil
		}
		if match, ok := parsed.Match(path, string(data)); ok {
			found = append(found, match)
		}
		return nil
	})
	if err != nil {
		return Matches{}, boardError(err)
	}
	if found, err = memory.Rank(found); err != nil {
		return Matches{}, boardError(err)
	}
	for _, m := range found {
		match := Match{Path: m.Path, Terms: m.Terms, Lines: []Line{}, MoreLines: m.MoreLines}
		for _, line := range m.Lines {
			match.Lines = append(match.Lines, Line(line))
		}
		out.Matches = append(out.Matches, match)
		out.MoreFiles = m.MoreFiles
	}
	return out, nil
}
