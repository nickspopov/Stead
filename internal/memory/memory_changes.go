package memory

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ConversationTrailer is the commit-message trailer that names the Stead
// conversation whose write made a commit.
const ConversationTrailer = "Stead-Conversation"

// WriterTrailer names the kind of a writer whose conversation is deleted
// after its work, so that the commit alone still tells it.
const WriterTrailer = "Stead-Writer"

// Writer is who made a commit, from its trailers; both are empty without them.
type Writer struct{ Conversation, Kind string }

// FileChange is one committed file that differs between two revisions.
type FileChange struct {
	Path string
	// Status is "new", "changed" or "deleted".
	Status string
	// Subject and CommittedNS are the first line of the message and the time
	// of the newest commit in from..to that touched Path.
	Subject     string
	CommittedNS int64
	// Writers made the commits in from..to that touched Path, newest first.
	Writers []Writer
}

// Root reports whether the file is shown whole in the snapshot.
func (c FileChange) Root() bool { return !strings.Contains(c.Path, "/") }

// Changes compares two pinned revisions.
type Changes struct {
	From, To string
	// Missing is set when Git reports from as gone; Files is then empty.
	Missing bool
	// Files are root files first, then nested ones, each sorted by path.
	Files []FileChange
}

// ChangesAt compares the trees of two pinned revisions, so edits that cancel
// out list nothing and a deferred file whose description stayed the same is
// still listed.
func (m *Memory) ChangesAt(ctx context.Context, from, to string) (Changes, error) {
	changes := Changes{From: from, To: to}
	if err := m.validateRepository(); err != nil {
		return changes, err
	}
	if err := m.validateRevision(ctx, to); err != nil {
		return changes, err
	}
	if from == to {
		return changes, nil
	}
	if err := revisionSyntax(from); err != nil {
		return changes, err
	}
	gone, err := m.missing(ctx, from)
	if err != nil || gone {
		changes.Missing = gone
		return changes, err
	}
	before, err := m.entries(ctx, from)
	if err != nil {
		return changes, err
	}
	after, err := m.entries(ctx, to)
	if err != nil {
		return changes, err
	}
	var roots, nested []FileChange
	add := func(path, status string) {
		c := FileChange{Path: path, Status: status}
		if c.Root() {
			roots = append(roots, c)
		} else {
			nested = append(nested, c)
		}
	}
	for i, j := 0, 0; i < len(before) || j < len(after); {
		switch {
		case j == len(after) || i < len(before) && before[i].path < after[j].path:
			add(before[i].path, "deleted")
			i++
		case i == len(before) || after[j].path < before[i].path:
			add(after[j].path, "new")
			j++
		default:
			if before[i].oid != after[j].oid {
				add(after[j].path, "changed")
			}
			i++
			j++
		}
	}
	changes.Files = append(roots, nested...)
	if len(changes.Files) == 0 {
		return changes, nil
	}
	authors, err := m.authors(ctx, from, to)
	if err != nil {
		return changes, err
	}
	for i, c := range changes.Files {
		a := authors[c.Path]
		changes.Files[i].Subject, changes.Files[i].CommittedNS, changes.Files[i].Writers = a.subject, a.committedNS, a.writers
	}
	return changes, nil
}

// author is the subject and time of the newest commit that touched a path,
// and the writers of all of them.
type author struct {
	subject     string
	committedNS int64
	writers     []Writer
}

// authors maps each path touched in from..to to its author.
func (m *Memory) authors(ctx context.Context, from, to string) (map[string]author, error) {
	out, err := m.command(ctx, nil, nil, "log", "-z", "--no-renames", "--name-only",
		"--format=%x1e%s%x1f%ct%x1f%(trailers:key="+ConversationTrailer+",valueonly,separator=%x2c)%x1f%(trailers:key="+WriterTrailer+",valueonly,separator=%x2c)%x1f", from+".."+to)
	if err != nil {
		return nil, err
	}
	authors := map[string]author{}
	for _, record := range strings.Split(out, "\x1e") {
		fields := strings.SplitN(record, "\x1f", 5)
		if len(fields) != 5 {
			continue
		}
		seconds, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("commit time: %w", err)
		}
		writer := Writer{strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3])}
		for _, path := range strings.Split(strings.TrimLeft(fields[4], "\x00\n"), "\x00") {
			if path == "" {
				continue
			}
			a, seen := authors[path]
			if !seen {
				a = author{subject: fields[0], committedNS: seconds * 1e9}
			}
			if !slices.Contains(a.writers, writer) {
				a.writers = append(a.writers, writer)
			}
			authors[path] = a
		}
	}
	return authors, nil
}

// DiffAt returns the unified diff of one file between two revisions,
// without Git's file header.
func (m *Memory) DiffAt(ctx context.Context, from, to, path string) (string, error) {
	if err := validPath(path); err != nil {
		return "", err
	}
	for _, revision := range []string{from, to} {
		if err := revisionSyntax(revision); err != nil {
			return "", err
		}
	}
	out, err := m.command(ctx, nil, nil, "diff", "--no-color", "--no-ext-diff", "--no-renames", "--unified=2", from, to, "--", ":(literal)"+path)
	if err != nil {
		return "", err
	}
	if at := strings.Index(out, "\n@@"); at >= 0 {
		return out[at+1:], nil
	}
	return "", nil
}

// SnapshotAt renders the snapshot of a pinned revision.
func (m *Memory) SnapshotAt(ctx context.Context, revision string) (Snapshot, error) {
	if err := m.validateRepository(); err != nil {
		return Snapshot{}, err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		return Snapshot{}, err
	}
	return m.snapshotAt(ctx, revision)
}

// HasCommit reports whether Git still has the commit revision.
func (m *Memory) HasCommit(ctx context.Context, revision string) (bool, error) {
	if err := m.validateRepository(); err != nil {
		return false, err
	}
	if err := revisionSyntax(revision); err != nil {
		return false, err
	}
	gone, err := m.missing(ctx, revision)
	return !gone, err
}

// missing reports whether Git records revision as missing. Only Git's own
// "missing" record counts; any other failure is an error, so a caller never
// advances past unseen changes.
func (m *Memory) missing(ctx context.Context, revision string) (bool, error) {
	out, err := m.command(ctx, []byte(revision+"\n"), nil, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return false, err
	}
	switch out {
	case revision + " missing\n":
		return true, nil
	case revision + " commit\n":
		return false, nil
	}
	return false, fmt.Errorf("memory revision %s is not a commit", revision)
}
