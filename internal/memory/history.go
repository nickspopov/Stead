package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// File history: the owner's read-only view of how one committed memory file
// changed. Every read is pinned to a revision that main still reaches, and
// every version to a commit that revision reaches, so a client can neither
// name an arbitrary object nor read history that a rewrite dropped.

// MaxHistoryVersions caps one history page.
const MaxHistoryVersions = 100

// maxAuthorBytes clips a commit author's name; email is never returned.
const maxAuthorBytes = 120

// Version is one commit that changed a file, newest first in History.
type Version struct {
	Commit  string
	Parent  string // first parent; "" for the root commit
	Time    int64  // committer time, unix seconds
	Author  string // author name only
	Message string // clipped to maxLogMessageBytes
	Change  string // "added", "modified" or "deleted"
}

// History is one page of a file's versions at a pinned revision. Next is the
// offset of the following page, 0 when there is none; offsets are stable
// because the pinned revision's history never changes.
type History struct {
	Revision string
	Path     string
	Versions []Version
	Next     int
}

// VersionSide is a file at one commit; Content is nil where the file is absent.
type VersionSide struct {
	Commit  string
	Content *string
}

// VersionPair is a file at Commit beside the same file at Commit's first
// parent (Previous is nil for the root commit).
type VersionPair struct {
	Revision string
	Path     string
	Current  VersionSide
	Previous *VersionSide
}

// ErrHistoryScope reports a revision or commit outside the reachable history.
var ErrHistoryScope = errors.New("memory revision is not in the current history")

// isAncestor reports whether commit is reachable from tip; both are SHAs.
func (m *Memory) isAncestor(ctx context.Context, commit, tip string) (bool, error) {
	_, err := m.command(ctx, nil, nil, "merge-base", "--is-ancestor", commit, tip)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// pinnedHistory validates path and revision: revision is a commit that main
// reaches now, and path is a file of it.
func (m *Memory) pinnedHistory(ctx context.Context, revision, path string) error {
	if err := validPath(path); err != nil {
		return err
	}
	if err := m.validateRepository(); err != nil {
		return err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		return err
	}
	head, err := m.revision(ctx)
	if err != nil {
		return err
	}
	ok, err := m.isAncestor(ctx, revision, head)
	if err != nil {
		return err
	}
	if !ok {
		return ErrHistoryScope
	}
	present, err := m.objectsAt(ctx, path, revision)
	if err != nil {
		return err
	}
	if _, ok := present[revision]; !ok {
		return fmt.Errorf("%w: %s", os.ErrNotExist, path)
	}
	return nil
}

// objectsAt resolves "<commit>:<path>" specs with one batch-check; a missing
// path maps to no entry. Like the tree validation of entries, anything but a
// regular non-executable blob (mode 100644) is refused: an executable, a
// symlink or a submodule at path fails the whole read.
func (m *Memory) objectsAt(ctx context.Context, path string, commits ...string) (map[string]entry, error) {
	var input strings.Builder
	for _, c := range commits {
		input.WriteString(c + ":" + path + "\n")
	}
	out, err := m.command(ctx, []byte(input.String()), nil, "cat-file", "--batch-check=%(objectmode) %(objectname) %(objecttype) %(objectsize)")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(commits) {
		return nil, errors.New("invalid memory object batch")
	}
	found := map[string]entry{}
	for i, line := range lines {
		if line == commits[i]+":"+path+" missing" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "100644" || fields[2] != "blob" {
			return nil, errors.New("memory history requires regular non-executable files")
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return nil, errors.New("invalid memory object batch")
		}
		found[commits[i]] = entry{path: path, oid: fields[1], size: size}
	}
	return found, nil
}

// HistoryAt lists up to limit versions of path reachable from revision along
// first parents, newest first, starting offset versions in.
func (m *Memory) HistoryAt(ctx context.Context, revision, path string, offset, limit int) (History, error) {
	history := History{Revision: revision, Path: path, Versions: []Version{}}
	if limit < 1 || limit > MaxHistoryVersions {
		return history, fmt.Errorf("memory history limit must be 1..%d", MaxHistoryVersions)
	}
	if offset < 0 {
		return history, errors.New("memory history offset must not be negative")
	}
	if err := m.pinnedHistory(ctx, revision, path); err != nil {
		return history, err
	}
	out, err := m.command(ctx, nil, nil, "log", "--first-parent", "--root", "--no-renames", "--no-abbrev", "-z", "--format=%H", "--raw",
		"--skip="+strconv.Itoa(offset), "-n", strconv.Itoa(limit+1), revision, "--", ":(literal)"+path)
	if err != nil {
		return history, err
	}
	type change struct{ commit, status string }
	var changes []change
	// -z output: "<hash>\x00\n:<raw record>\x00<path>\x00" per commit. The
	// path is consumed by position, since a valid path may start with ":".
	expectPath := false
	for _, token := range strings.Split(out, "\x00") {
		if expectPath {
			if token != path {
				return history, errors.New("invalid memory history record")
			}
			expectPath = false
			continue
		}
		token = strings.TrimPrefix(token, "\n")
		switch {
		case token == "":
		case revisionSyntax(token) == nil:
			changes = append(changes, change{commit: token})
		case token[0] == ':' && len(changes) > 0 && changes[len(changes)-1].status == "":
			// ":oldmode newmode oldoid newoid status"; one path per commit.
			fields := strings.Fields(token)
			if len(fields) != 5 {
				return history, errors.New("invalid memory history record")
			}
			changes[len(changes)-1].status = fields[4]
			expectPath = true
		default:
			return history, errors.New("invalid memory history record")
		}
	}
	if len(changes) > limit {
		changes = changes[:limit]
		history.Next = offset + limit
	}
	if len(changes) == 0 {
		return history, nil
	}
	commits := make([]string, len(changes))
	for i, c := range changes {
		commits[i] = c.commit
	}
	meta, err := m.commits(ctx, commits)
	if err != nil {
		return history, err
	}
	for _, c := range changes {
		v := meta[c.commit]
		switch c.status {
		case "A":
			v.Change = "added"
		case "D":
			v.Change = "deleted"
		default:
			v.Change = "modified"
		}
		history.Versions = append(history.Versions, v)
	}
	return history, nil
}

// commits reads commit objects with one cat-file --batch and parses them
// strictly: first parent, committer time, author name and message.
func (m *Memory) commits(ctx context.Context, hashes []string) (map[string]Version, error) {
	out, err := m.command(ctx, []byte(strings.Join(hashes, "\n")+"\n"), nil, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	versions := make(map[string]Version, len(hashes))
	for _, hash := range hashes {
		header, rest, ok := strings.Cut(out, "\n")
		var oid, kind string
		var size int
		if !ok {
			return nil, errors.New("truncated memory commit batch")
		}
		if _, err = fmt.Sscan(header, &oid, &kind, &size); err != nil || oid != hash || kind != "commit" {
			return nil, errors.New("invalid memory commit batch record")
		}
		if len(rest) <= size || rest[size] != '\n' {
			return nil, errors.New("truncated memory commit batch")
		}
		versions[hash] = parseCommit(hash, rest[:size])
		out = rest[size+1:]
	}
	return versions, nil
}

func parseCommit(hash, object string) Version {
	v := Version{Commit: hash}
	headers, message, _ := strings.Cut(object, "\n\n")
	for _, line := range strings.Split(headers, "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "parent":
			if v.Parent == "" {
				v.Parent = value
			}
		case "author":
			if name, _, ok := strings.Cut(value, " <"); ok {
				v.Author = clean(name, maxAuthorBytes, false)
			}
		case "committer":
			// "Name <email> seconds zone"
			fields := strings.Fields(value[strings.LastIndex(value, ">")+1:])
			if len(fields) == 2 {
				v.Time, _ = strconv.ParseInt(fields[0], 10, 64)
			}
		}
	}
	v.Message = clean(strings.TrimSpace(message), maxLogMessageBytes, true)
	return v
}

// clean drops control characters (keeping newlines and tabs when multiline)
// and invalid UTF-8, then clips to limit bytes on a rune boundary.
func clean(s string, limit int, multiline bool) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "") {
		if r < 32 && !(multiline && (r == '\n' || r == '\t')) || r == 127 {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > limit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// VersionAt reads path at commit and at commit's first parent. commit must be
// reachable from revision, and revision from main.
func (m *Memory) VersionAt(ctx context.Context, revision, commit, path string) (VersionPair, error) {
	pair := VersionPair{Revision: revision, Path: path, Current: VersionSide{Commit: commit}}
	if err := revisionSyntax(commit); err != nil {
		return pair, err
	}
	if err := m.pinnedHistory(ctx, revision, path); err != nil {
		return pair, err
	}
	if err := m.validateRevision(ctx, commit); err != nil {
		return pair, err
	}
	ok, err := m.isAncestor(ctx, commit, revision)
	if err != nil {
		return pair, err
	}
	if !ok {
		return pair, ErrHistoryScope
	}
	meta, err := m.commits(ctx, []string{commit})
	if err != nil {
		return pair, err
	}
	sides := []string{commit}
	if parent := meta[commit].Parent; parent != "" {
		pair.Previous = &VersionSide{Commit: parent}
		sides = append(sides, parent)
	}
	objects, err := m.objectsAt(ctx, path, sides...)
	if err != nil {
		return pair, err
	}
	var want []entry
	for _, side := range sides {
		if e, ok := objects[side]; ok {
			if e.size > MaxBlobBytes {
				return pair, fmt.Errorf("memory blob exceeds %d byte safety cap", MaxBlobBytes)
			}
			want = append(want, e)
		}
	}
	contents := map[string]string{}
	if len(want) > 0 {
		if contents, err = m.blobs(ctx, dedupe(want)); err != nil {
			return pair, err
		}
	}
	read := func(side string) (*string, error) {
		e, ok := objects[side]
		if !ok {
			return nil, nil
		}
		content := strings.Clone(contents[e.oid])
		if err := validContent(path, content); err != nil {
			return nil, err
		}
		return &content, nil
	}
	if pair.Current.Content, err = read(commit); err != nil {
		return pair, err
	}
	if pair.Previous != nil {
		if pair.Previous.Content, err = read(pair.Previous.Commit); err != nil {
			return pair, err
		}
	}
	return pair, nil
}

// dedupe drops repeated blobs: an unchanged side shares its object id.
func dedupe(entries []entry) []entry {
	seen := map[string]bool{}
	out := entries[:0:0]
	for _, e := range entries {
		if !seen[e.oid] {
			seen[e.oid] = true
			out = append(out, e)
		}
	}
	return out
}
