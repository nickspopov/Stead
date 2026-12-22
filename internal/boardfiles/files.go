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

	"golang.org/x/sys/unix"

	"github.com/nickspopov/stead/internal/memory"
)

const (
	MaxFileBytes   = 1 << 20
	maxPathBytes   = 1024
	maxDepth       = 32
	maxListEntries = 2000
	maxScanEntries = 10000 // of one list or search, hidden ones included
	// The matcher is made for memory files. Larger ones, or more terms, could take
	// it seconds and hundreds of megabytes when a text consists of matches.
	maxSearchFile  = 256 << 10
	maxSearchTerms = 16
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

// open opens the regular file name in dir for reading. The caller closes it.
func (f *Folder) open(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	seen, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if seen.Mode()&fs.ModeSymlink != 0 {
		return nil, nil, errSymlink
	}
	if !seen.Mode().IsRegular() {
		return nil, nil, errNotFound
	}
	// Not blocking, in case a pipe took the place of the file that Lstat saw.
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && !os.SameFile(seen, info) {
		err = errNotFound
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// load reads the text file name in dir.
func (f *Folder) load(dir *os.Root, name string) ([]byte, fs.FileInfo, error) {
	file, info, err := f.open(dir, name)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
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

// holds checks that dir, opened for the folder at parts, is still there: an
// open folder can be moved out of the granted one.
func (f *Folder) holds(dir *os.Root, parts []string) error {
	now, err := f.folder(parts, false)
	if err == nil {
		same := sameFolder(dir, now)
		now.Close()
		if same {
			return nil
		}
	}
	return errMoved
}

// holdsAt is holds for the folder of the file at path, and for the granted one.
func (f *Folder) holdsAt(dir *os.Root, path string) error {
	parts, err := split(path)
	if err != nil {
		return err
	}
	if err = f.verify(); err != nil {
		return err
	}
	return f.holds(dir, parts[:len(parts)-1])
}

// expect runs do if the file at path still has the version its caller read.
func (f *Folder) expect(path, want string, do func(dir *os.Root, name string, info fs.FileInfo) error) error {
	if want == "" {
		return &Error{Invalid, "pass the version that read returned"}
	}
	return f.at(path, false, func(dir *os.Root, name string) error {
		data, info, err := f.load(dir, name)
		if err != nil {
			return err
		}
		if version(data) != want {
			return errConflict
		}
		if err = f.holdsAt(dir, path); err != nil {
			return err
		}
		return do(dir, name, info)
	})
}

var errMoved = &Error{Unavailable, "a folder was moved or replaced during the call; try again"}

var errConflict = &Error{Conflict, "the file changed since it was read"}

func (f *Folder) Read(path string) (File, error) {
	var out File
	err := f.at(path, false, func(dir *os.Root, name string) error {
		data, _, err := f.load(dir, name)
		if err != nil {
			return err
		}
		out = File{path, string(data), version(data)}
		return f.holdsAt(dir, path)
	})
	if err != nil {
		return File{}, boardError(err)
	}
	return out, nil
}

// A change puts new content in a hidden temporary file first. Right before the
// rename it checks once more the version, and that every folder is where the
// path says, so only another program in that instant can come between.

// stage writes data to a new hidden file in dir.
func stage(dir *os.Root, data []byte, mode fs.FileMode) (string, error) {
	tmp := ".stead-" + rand.Text() + ".tmp"
	file, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		dir.Remove(tmp)
	}
	return tmp, err
}

// Write replaces the text of an existing file and keeps its permission bits.
func (f *Folder) Write(path, text, want string, commit Commit) (Saved, error) {
	if err := checkText([]byte(text)); err != nil {
		return Saved{}, err
	}
	err := f.expect(path, want, func(dir *os.Root, name string, before fs.FileInfo) error {
		// A rename would replace a file that its permissions protect from writing.
		file, err := dir.OpenFile(name, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		file.Close()
		tmp, err := stage(dir, []byte(text), 0o600)
		if err != nil {
			return err
		}
		defer dir.Remove(tmp) // gone after a rename
		if err = dir.Chmod(tmp, before.Mode().Perm()); err != nil {
			return err
		}
		return f.commit(commit, func() error {
			return f.expect(path, want, func(now *os.Root, name string, info fs.FileInfo) error {
				if !sameFolder(dir, now) || info.Mode() != before.Mode() {
					return errConflict
				}
				return now.Rename(tmp, name)
			})
		})
	})
	return Saved{path, version([]byte(text))}, boardError(err)
}

func sameFolder(a, b *os.Root) bool {
	x, errX := a.Stat(".")
	y, errY := b.Stat(".")
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// commit runs change in the caller's commit, if the granted folder is still at its path.
func (f *Folder) commit(commit Commit, change func() error) error {
	return commit(func() error {
		if err := f.verify(); err != nil {
			return err
		}
		return change()
	})
}

// Create makes a new text file, and the folders above it that are missing.
func (f *Folder) Create(path, text string, commit Commit) (Saved, error) {
	data := []byte(text)
	if err := checkText(data); err != nil {
		return Saved{}, err
	}
	return Saved{path, version(data)}, f.create(path, data, commit)
}

func (f *Folder) create(path string, data []byte, commit Commit) error {
	return boardError(f.commit(commit, func() error {
		return f.at(path, true, func(dir *os.Root, name string) error {
			tmp, err := stage(dir, data, 0o666)
			if err != nil {
				return err
			}
			defer dir.Remove(tmp) // gone after the move
			if err = f.holdsAt(dir, path); err != nil {
				return err
			}
			return moveNew(dir, tmp, dir, name)
		})
	}))
}

// Rename moves a file to a path that does not exist, and makes missing folders above it.
func (f *Folder) Rename(from, to, want string, commit Commit) (Saved, error) {
	if _, err := split(to); err != nil {
		return Saved{}, err
	}
	// The first pass refuses, and reads a slow file, before commit makes others wait.
	err := f.expect(from, want, func(*os.Root, string, fs.FileInfo) error { return nil })
	if err == nil {
		err = f.commit(commit, func() error {
			return f.at(to, true, func(target *os.Root, name string) error {
				return f.expect(from, want, func(dir *os.Root, old string, info fs.FileInfo) error {
					// A new spelling of the same name on a file system that ignores letter case.
					if now, err := target.Lstat(name); err == nil && os.SameFile(now, info) && sameFolder(dir, target) && strings.EqualFold(old, name) {
						return dir.Rename(old, name)
					}
					if err := f.holdsAt(target, to); err != nil {
						return err
					}
					return moveNew(dir, old, target, name)
				})
			})
		})
	}
	return Saved{to, want}, boardError(err)
}

func (f *Folder) Remove(path, want string, commit Commit) (Saved, error) {
	err := f.expect(path, want, func(*os.Root, string, fs.FileInfo) error { return nil })
	if err == nil {
		err = f.commit(commit, func() error {
			return f.expect(path, want, func(dir *os.Root, name string, _ fs.FileInfo) error {
				return withFD(dir, func(fd int) error { return unix.Unlinkat(fd, name, 0) }) // never a folder
			})
		})
	}
	return Saved{Path: path}, boardError(err)
}

// moveNew renames a file in from to a name in to that must not exist, in one step.
func moveNew(from *os.Root, old string, to *os.Root, name string) error {
	return withFD(from, func(fromFD int) error {
		return withFD(to, func(toFD int) error { return renameExclusive(fromFD, old, toFD, name) })
	})
}

func withFD(dir *os.Root, do func(fd int) error) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer file.Close()
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var result error
	if err = conn.Control(func(fd uintptr) { result = do(int(fd)) }); err != nil {
		return err
	}
	return result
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
	scan = func(dir *os.Root, parts []string) (err error) {
		// However the scan ends: what a folder that moved away has now is not the board's.
		defer func() {
			if moved := f.holds(dir, parts); moved != nil {
				err = moved
			}
		}()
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
			if errors.Is(err, errStop) || errors.Is(err, errMoved) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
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
	if err == nil {
		err = f.verify()
	}
	return out, boardError(err)
}

// Search finds the text files whose path or text has any term of query. Files
// that Read refuses are left out.
func (f *Folder) Search(ctx context.Context, query string) (Matches, error) {
	parsed, err := memory.ParseQuery(query)
	if err != nil {
		return Matches{}, &Error{Invalid, err.Error()}
	}
	if parsed.Terms() > maxSearchTerms {
		return Matches{}, &Error{Invalid, "a search can have at most 16 words or phrases"}
	}
	out := Matches{Matches: []Match{}}
	var found []memory.Match
	read := int64(0)
	limited, cancel := context.WithTimeout(ctx, maxSearchTime)
	defer cancel()
	out.Truncated, err = f.walk(limited, "", true, func(dir *os.Root, path string, info fs.FileInfo) error {
		if info.IsDir() || info.Size() > maxSearchFile {
			return nil
		}
		if read += info.Size(); read > maxSearchBytes {
			return errStop
		}
		data, _, err := f.load(dir, path[strings.LastIndexByte(path, '/')+1:])
		if err != nil {
			return nil
		}
		if len(data) > maxSearchFile { // grew meanwhile
			return nil
		}
		if match, ok := parsed.Match(path, string(data)); ok {
			found = append(found, match)
		}
		return nil
	})
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		out.Truncated, err = true, nil
	}
	if err == nil {
		err = f.verify()
	}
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
