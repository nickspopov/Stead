package memory

import (
	"context"
	"fmt"
	"strings"
)

// ConversationTrailer is the commit-message trailer that names the Stead
// conversation whose write made a commit.
const ConversationTrailer = "Stead-Conversation"

// FileChange is one committed file that differs between two revisions.
type FileChange struct {
	Path string
	// Status is "new", "changed" or "deleted".
	Status string
	// Conversation and Subject come from the newest commit in from..to that
	// touched Path: its ConversationTrailer (empty when it has none) and the
	// first line of its message.
	Conversation, Subject string
	// Others is set when a different writer also touched Path in from..to.
	Others bool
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
		changes.Files[i].Conversation, changes.Files[i].Subject, changes.Files[i].Others = a.conversation, a.subject, a.others
	}
	return changes, nil
}

// author is the trailer and subject of the newest commit that touched a path.
type author struct {
	conversation, subject string
	others                bool // an older commit has another trailer
}

// authors maps each path touched in from..to to its author.
func (m *Memory) authors(ctx context.Context, from, to string) (map[string]author, error) {
	out, err := m.command(ctx, nil, nil, "log", "-z", "--no-renames", "--name-only",
		"--format=%x1e%s%x1f%(trailers:key="+ConversationTrailer+",valueonly,separator=%x2c)%x1f", from+".."+to)
	if err != nil {
		return nil, err
	}
	authors := map[string]author{}
	for _, record := range strings.Split(out, "\x1e") {
		fields := strings.SplitN(record, "\x1f", 3)
		if len(fields) != 3 {
			continue
		}
		for _, path := range strings.Split(strings.TrimLeft(fields[2], "\x00\n"), "\x00") {
			if path == "" {
				continue
			}
			conversation := strings.TrimSpace(fields[1])
			a, seen := authors[path]
			if !seen {
				a = author{conversation: conversation, subject: fields[0]}
			}
			a.others = a.others || a.conversation != conversation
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
