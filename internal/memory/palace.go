// Memory palace: progressive navigation of committed deferred memory.
// Root files are already in the prompt; ListAt opens one directory at a time,
// browsing directories without a new store.
package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxListEntries caps one directory listing; Total reports the uncapped count.
const MaxListEntries = 50

// maxDescriptionChars bounds derived one-line descriptions in listings.
const maxDescriptionChars = 200

// ListEntry is one direct child of a listed memory directory.
type ListEntry struct {
	Path        string // memory-relative; directories end with "/"
	Directory   bool
	Description string // derived, never authoritative content
	LastEdited  int64  // unix seconds of newest commit touching this child
}

// Listing is one opened memory directory at a pinned revision.
type Listing struct {
	Revision string
	Dir      string // "" is the memory root
	Index    string // the directory's MEMORY.md content, "" when absent
	Entries  []ListEntry
	Total    int // direct children before the MaxListEntries cap
}

// validDir validates a directory argument with the same confinement rules as
// validPath, minus the Markdown suffix requirement. "" denotes the root.
func validDir(dir string) error {
	if dir == "" {
		return nil
	}
	// The segment checks below reject ".", "..", empty, and dot-prefixed
	// segments, so no cleaned-path comparison is needed.
	if strings.Contains(dir, "\\") || strings.HasPrefix(dir, "/") || strings.HasSuffix(dir, "/") {
		return fmt.Errorf("invalid memory directory %q", dir)
	}
	for _, part := range strings.Split(dir, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return fmt.Errorf("invalid memory directory %q", dir)
		}
	}
	for _, r := range dir {
		if r < 32 || r == 127 {
			return errors.New("control character in memory directory")
		}
	}
	return nil
}

// frontmatterDescription returns the single-line "description:" scalar of a
// leading frontmatter block and the lines after that block.
func frontmatterDescription(content string) (string, []string) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[0] == "---" {
		var description string
		for i := 1; i < len(lines) && i < 64; i++ {
			line := lines[i]
			if line == "---" {
				return description, lines[i+1:]
			}
			if strings.HasPrefix(line, "description:") {
				value := strings.TrimSpace(strings.TrimPrefix(line, "description:"))
				if !strings.HasPrefix(value, ">") && !strings.HasPrefix(value, "|") {
					description = strings.Trim(value, `"'`)
				}
			}
		}
	}
	return "", lines
}

func clipRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-3]) + "..."
}

// describeContent derives a bounded one-line summary: frontmatter
// "description:" scalar first, then the first
// Markdown heading or prose line. It is a navigation hint only, not verified memory.
func describeContent(content string) string { return describe(content, false) }

// describeIndex describes a directory by its MEMORY.md. The heading usually
// repeats the directory's name, so prose comes before it.
func describeIndex(content string) string { return describe(content, true) }

func describe(content string, index bool) string {
	description, body := frontmatterDescription(content)
	if description != "" {
		return clipRunes(description, maxDescriptionChars)
	}
	heading, fenced := "", false
	for _, line := range body {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || trimmed == "" || strings.HasPrefix(trimmed, "---") {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if heading == "" {
				heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			}
			if heading != "" && !index {
				break
			}
			continue
		}
		if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") ||
			strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "`") ||
			strings.HasPrefix(trimmed, "<") {
			continue
		}
		if strings.TrimLeft(line, " \t") != line {
			continue // the wrapped rest of a list item
		}
		return clipRunes(trimmed, maxDescriptionChars)
	}
	return clipRunes(heading, maxDescriptionChars)
}

// lastEdited maps each direct child of dir to its newest commit time (seconds).
// git log prints newest first, so the first sighting of a child wins. Paths
// never seen in history keep zero and sort last.
func (m *Memory) lastEdited(ctx context.Context, revision, dir string) (map[string]int64, error) {
	pathspec := "."
	if dir != "" {
		pathspec = dir
	}
	out, err := m.command(ctx, nil, nil, "log", "--format=%x00%ct", "--name-only", revision, "--", pathspec)
	if err != nil {
		return nil, err
	}
	edited := map[string]int64{}
	commitTime := int64(0)
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "\x00") {
			seconds, parseErr := strconv.ParseInt(strings.TrimSpace(line[1:]), 10, 64)
			if parseErr != nil {
				return nil, fmt.Errorf("invalid git log timestamp: %w", parseErr)
			}
			commitTime = seconds
			continue
		}
		if line == "" {
			continue
		}
		relative := strings.TrimPrefix(line, prefix)
		child := strings.SplitN(relative, "/", 2)[0]
		if child != "" {
			if _, seen := edited[child]; !seen {
				edited[child] = commitTime
			}
		}
	}
	return edited, nil
}

// Commit is one memory history entry.
type Commit struct {
	Hash    string `json:"hash"`
	Time    string `json:"time"`
	Message string `json:"message"`
}

// maxLogMessageBytes clips each commit message so a full log stays small.
const maxLogMessageBytes = 500

// LogAt lists up to limit commits reachable from revision that touch path
// (a file or directory; "" means all), newest first.
func (m *Memory) LogAt(ctx context.Context, revision, path string, limit int) ([]Commit, error) {
	if limit < 1 || limit > 50 {
		return nil, errors.New("memory log limit must be 1..50")
	}
	if err := validDir(path); err != nil {
		return nil, err
	}
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		return nil, err
	}
	pathspec := "."
	if path != "" {
		pathspec = ":(literal)" + path
	}
	out, err := m.command(ctx, nil, nil, "log", "-z", "--format=%H%x00%cI%x00%B", "-n", strconv.Itoa(limit), revision, "--", pathspec)
	if err != nil {
		return nil, err
	}
	commits := []Commit{}
	fields := strings.Split(out, "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		message := strings.TrimSpace(fields[i+2])
		if len(message) > maxLogMessageBytes {
			cut := maxLogMessageBytes
			for !utf8.RuneStart(message[cut]) {
				cut--
			}
			message = message[:cut]
		}
		commits = append(commits, Commit{Hash: fields[i], Time: fields[i+1], Message: message})
	}
	return commits, nil
}

// List pins the current main SHA once. ListAt supports an already pinned request.
func (m *Memory) List(ctx context.Context, dir string) (Listing, error) {
	sha, err := m.revision(ctx)
	if err != nil {
		return Listing{}, err
	}
	return m.ListAt(ctx, sha, dir)
}

// ListAt opens one committed directory: its MEMORY.md index plus direct
// children with derived descriptions, most recently edited first. It never
// recurses; deeper levels are separate calls.
func (m *Memory) ListAt(ctx context.Context, revision, dir string) (Listing, error) {
	return m.ListView(ctx, Pinned(revision), dir)
}

// ListView lists a View; its own files count as edited when committed.
func (m *Memory) ListView(ctx context.Context, view View, dir string) (Listing, error) {
	revision := view.revision
	if err := m.validateRepository(); err != nil {
		return Listing{}, err
	}
	dir = strings.TrimSuffix(dir, "/") // as the deferred-memory snapshot prints directories
	if err := validDir(dir); err != nil {
		return Listing{}, err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		return Listing{}, err
	}
	entries, err := view.entries(ctx, m)
	if err != nil {
		return Listing{}, err
	}
	files := make(map[string]entry, len(entries))
	for _, e := range entries {
		files[e.path] = e
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	type child struct {
		directory bool
		file      entry // set for file children
	}
	children := map[string]child{}
	for _, e := range entries {
		if !strings.HasPrefix(e.path, prefix) {
			continue
		}
		rest := strings.TrimPrefix(e.path, prefix)
		name := strings.SplitN(rest, "/", 2)[0]
		if name == "MEMORY.md" && rest == name {
			continue // surfaced as the directory index, not an entry
		}
		if strings.Contains(rest, "/") {
			if _, ok := children[name]; !ok {
				children[name] = child{directory: true}
			}
			continue
		}
		children[name] = child{file: e}
	}
	if dir != "" && len(children) == 0 {
		if _, ok := files[dir+"/MEMORY.md"]; !ok {
			return Listing{}, fmt.Errorf("%w: %s", os.ErrNotExist, dir)
		}
	}
	edited, err := m.lastEdited(ctx, revision, dir)
	if err != nil {
		return Listing{}, err
	}
	for path, f := range view.own {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			name := strings.SplitN(rest, "/", 2)[0]
			edited[name] = max(edited[name], f.edited)
		}
	}
	names := make([]string, 0, len(children))
	for name := range children {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if edited[names[i]] != edited[names[j]] {
			return edited[names[i]] > edited[names[j]]
		}
		return names[i] < names[j]
	})
	listing := Listing{Revision: revision, Dir: dir, Total: len(names)}
	shown := names
	if len(shown) > MaxListEntries {
		shown = shown[:MaxListEntries]
	}
	// The index and shown files must read; a directory hint is best effort.
	var required, hints []entry
	if index, ok := files[prefix+"MEMORY.md"]; ok {
		required = append(required, index)
	}
	for _, name := range shown {
		if c := children[name]; !c.directory {
			required = append(required, c.file)
		} else if index, ok := files[prefix+name+"/MEMORY.md"]; ok && index.size <= MaxBlobBytes {
			hints = append(hints, index)
		}
	}
	descriptions := map[string]string{}
	err = m.readBlobs(ctx, required, func(e entry, content string) error {
		if err := validContent(e.path, content); err != nil {
			return err
		}
		if e.path == prefix+"MEMORY.md" {
			listing.Index = strings.Clone(content)
		} else {
			descriptions[e.path] = strings.Clone(describeContent(content))
		}
		return nil
	})
	if err != nil {
		return Listing{}, err
	}
	_ = m.readBlobs(ctx, hints, func(e entry, content string) error {
		if validContent(e.path, content) == nil {
			descriptions[strings.TrimSuffix(e.path, "MEMORY.md")] = strings.Clone(describeIndex(content))
		}
		return nil
	})
	for _, name := range shown {
		c := children[name]
		entry := ListEntry{Path: prefix + name, Directory: c.directory, LastEdited: edited[name]}
		if c.directory {
			entry.Path += "/"
		}
		entry.Description = descriptions[entry.Path]
		listing.Entries = append(listing.Entries, entry)
	}
	return listing, nil
}

// similarPaths returns up to 5 committed paths whose basename matches, for
// "did you mean" hints on failed reads.
func similarPaths(entries []entry, path string) []string {
	base := path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		base = path[i+1:]
	}
	var similar []string
	for _, e := range entries {
		if strings.HasSuffix(e.path, "/"+base) && e.path != path {
			similar = append(similar, e.path)
			if len(similar) == 5 {
				break
			}
		}
	}
	return similar
}
