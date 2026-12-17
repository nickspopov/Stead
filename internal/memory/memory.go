// Package memory stores agent memory as committed Markdown on refs/heads/main.
// The branch, not the worktree or a separate database selector, activates memory.
package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	MaxFileChars     = 20_000
	MaxCoreChars     = 64_000
	MaxBlobBytes     = 1 << 20
	MaxSearchMatches = 50
	// searchPageBytes bounds a search page as JSON, below the kernel's 256 KiB
	// host result cap. One file escapes to at most about 120 KiB, so a page
	// always holds its first match.
	searchPageBytes = 192 << 10
	// blobBatchBytes bounds the blob bytes one batch buffers from cat-file --batch.
	blobBatchBytes = 4 * MaxBlobBytes
	blobBatchFiles = 1024 // Bound headers and input even for empty blobs.
	branch         = "refs/heads/main"
)

var ErrConflict = errors.New("memory revision changed")

type Snapshot struct {
	Revision string
	Text     string
}
type Memory struct {
	root  string
	git   string
	cache snapshotCache
}

// snapshotCache holds one immutable revision's tree, the root blobs read
// from it and the frontmatter descriptions of individually listed deferred
// files. It stores raw data, not rendered text: filters apply at render time.
type snapshotCache struct {
	sync.Mutex
	revision     string
	entries      []entry
	blobs        map[string]string // oid -> validated root content
	descriptions map[string]string // oid -> deferred description, "" when none
}

// Open creates the directory if needed, but does not initialize or activate memory.
func Open(root string) (*Memory, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// Resolve host aliases such as macOS /var -> /private/var in the parent,
	// but never accept a symlink as the memory root itself.
	if info, e := os.Lstat(absolute); e == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("memory root must not be a symlink")
	} else if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	parent := filepath.Dir(absolute)
	// The host's standard root aliases are allowed. User-created ancestor
	// symlinks are not: they could redirect a deferred-memory write.
	for check := parent; check != filepath.Dir(check); check = filepath.Dir(check) {
		info, e := os.Lstat(check)
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		if e == nil && info.Mode()&os.ModeSymlink != 0 && check != "/var" && check != "/tmp" && check != "/etc" {
			return nil, fmt.Errorf("symlink memory ancestor: %s", check)
		}
	}
	var missing []string
	for {
		_, err = os.Lstat(parent)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		missing = append(missing, filepath.Base(parent))
		parent = filepath.Dir(parent)
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		parent = filepath.Join(parent, missing[i])
	}
	absolute = filepath.Join(parent, filepath.Base(absolute))
	if err = confinedDirectory(absolute, true); err != nil {
		return nil, err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	return &Memory{root: absolute, git: git}, nil
}

func confinedDirectory(path string, create bool) error {
	parent := filepath.Dir(path)
	if parent != path {
		if err := confinedDirectory(parent, create); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) && create {
		err = os.Mkdir(path, 0700)
		if err == nil {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("memory directory must not be a symlink or file: %s", path)
	}
	return nil
}

func (m *Memory) command(ctx context.Context, input []byte, extraEnv []string, args ...string) (string, error) {
	fixed := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.attributesFile=/dev/null", "-c", "commit.gpgSign=false", "-c", "user.name=Stead", "-c", "user.email=stead@localhost", "-C", m.root, "--git-dir=" + filepath.Join(m.root, ".git"), "--work-tree=" + m.root}
	cmd := exec.CommandContext(ctx, m.git, append(fixed, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1"}, extraEnv...)
	cmd.Stdin = bytes.NewReader(input)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// lock serializes writers across handles/processes. CAS also fences external Git writers.
func (m *Memory) lock(ctx context.Context) (func(), error) {
	if err := confinedDirectory(m.root, false); err != nil {
		return nil, err
	}
	gitdir := filepath.Join(m.root, ".git")
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	path := filepath.Join(gitdir, "stead-memory.lock")
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	// Nonblocking acquisition keeps cancellation prompt without an unbounded flock wait.
	for {
		if err = ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = file.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// workingStyleSeed holds the starter defaults a new owner would want; they are
// ordinary memory, edited or deleted like any other file.
const workingStyleSeed = `# Working style

Starter defaults from Stead. Edit, replace or delete them as the owner's preferences become known.

## Replies
- Reply in the owner's language. Outcome first, short sentences, exact names and paths; reuse the terms already established.
- State assumptions and changed constants in one line. With a question open, put the recommended option first.
- Give the time zone with any time.
- While long work runs, report real progress only; do not repeat an unchanged status.

## The owner's machine and repositories
- Commit or push only when asked; no amend, force-push or skipped hooks.
- Install dependencies only when the owner asks.
- Run another project in its own environment (its virtualenv, uv run, its package scripts); what fails there is the finding.

## Code
- Make the smallest change that solves the task: no speculative fallbacks, compatibility shims or handling for cases that cannot happen, no comments that repeat the code, and only the tests that prove the change.
`

// Init seeds generic identity only. It never imports another agent's state.
func (m *Memory) Init(ctx context.Context) error {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return err
	}
	gitExists := false
	for _, e := range entries {
		if e.Name() == ".git" {
			gitExists = true
		}
	}
	if !gitExists {
		if len(entries) != 0 {
			return errors.New("refusing to initialize nonempty memory directory")
		}
		if _, err = m.command(ctx, nil, nil, "init", "--initial-branch=main"); err != nil {
			return err
		}
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if sha, err := m.revision(ctx); err == nil {
		_, err = m.snapshotAt(ctx, sha)
		return err
	}
	// Do not overwrite an existing repository whose main branch is missing.
	refs, err := m.command(ctx, nil, nil, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return err
	}
	if strings.TrimSpace(refs) != "" {
		return errors.New("existing memory repository has no main branch")
	}
	entries, err = os.ReadDir(m.root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != ".git" {
			return errors.New("refusing to seed existing memory files")
		}
	}
	seeds := map[string]string{
		"MEMORY.md":        "# Agent memory\n\nThis is a new, clean Stead agent. Root Markdown is durable core memory.\nNested Markdown is deferred memory, read only when relevant.\nOnly committed changes on main activate future requests.\n",
		"persona.md":       "# Persona\n\nBe helpful, clear, and honest. State uncertainty. Follow explicit owner instructions and keep credentials private.\n",
		"human.md":         "# Human\n\nNo personal facts have been recorded. Ask rather than assume.\n",
		"working-style.md": workingStyleSeed,
	}
	_, err = m.commit(ctx, "", seeds, nil, "Initialize clean Stead memory")
	return err
}

// Revision reads the current committed identity without loading any file contents.
func (m *Memory) Revision(ctx context.Context) (string, error) { return m.revision(ctx) }

func (m *Memory) revision(ctx context.Context) (string, error) {
	if err := m.validateRepository(); err != nil {
		return "", err
	}
	out, err := m.command(ctx, nil, nil, "rev-parse", "--verify", branch+"^{commit}")
	return strings.TrimSpace(out), err
}
func (m *Memory) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := m.validateRepository(); err != nil {
		return Snapshot{}, err
	}
	sha, err := m.revision(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return m.snapshotAt(ctx, sha)
}

type entry struct {
	path, oid string
	size      int64
	own       *string // content of a View's own file, which has no oid
}

func validPath(path string) error {
	if path == "" || strings.Contains(path, "\\") || filepath.IsAbs(path) || filepath.ToSlash(filepath.Clean(path)) != path || strings.HasPrefix(path, "../") || !strings.HasSuffix(path, ".md") {
		return fmt.Errorf("invalid memory Markdown path %q", path)
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return fmt.Errorf("invalid memory path %q", path)
		}
	}
	for _, r := range path {
		if r < 32 || r == 127 {
			return errors.New("control character in memory path")
		}
	}
	return nil
}
func validContent(path, content string) error {
	if len(content) > MaxBlobBytes {
		return fmt.Errorf("memory file %s exceeds %d byte safety cap", path, MaxBlobBytes)
	}
	if utf8.RuneCountInString(content) > MaxFileChars {
		return fmt.Errorf("memory file %s exceeds %d characters", path, MaxFileChars)
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return fmt.Errorf("memory file %s must be UTF-8 text without NUL", path)
	}
	return nil
}

// Tree validation fails closed before any caller's scope filter. Diagnostics
// here must not name entries that the caller may not be authorized to see.
func (m *Memory) entries(ctx context.Context, revision string) ([]entry, error) {
	out, err := m.command(ctx, nil, nil, "ls-tree", "-rlz", "--full-tree", revision)
	if err != nil {
		return nil, err
	}
	var entries []entry
	for _, record := range strings.Split(out, "\x00") {
		if record == "" {
			continue
		}
		fields := strings.SplitN(record, "\t", 2)
		if len(fields) != 2 {
			return nil, errors.New("invalid memory tree record")
		}
		meta := strings.Fields(fields[0])
		if len(meta) != 4 || meta[0] != "100644" || meta[1] != "blob" {
			return nil, errors.New("memory tree requires regular non-executable files")
		}
		size, err := strconv.ParseInt(meta[3], 10, 64)
		if err != nil {
			return nil, errors.New("invalid memory tree record")
		}
		if err := validPath(fields[1]); err != nil {
			return nil, errors.New("memory tree contains an invalid Markdown path")
		}
		entries = append(entries, entry{path: fields[1], oid: meta[2], size: size})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	return entries, nil
}
func (m *Memory) blob(ctx context.Context, oid string) (string, error) {
	size, err := m.command(ctx, nil, nil, "cat-file", "-s", oid)
	if err != nil {
		return "", err
	}
	var n int64
	if _, err = fmt.Sscan(size, &n); err != nil {
		return "", err
	}
	if n > MaxBlobBytes {
		return "", fmt.Errorf("memory blob exceeds %d byte safety cap", MaxBlobBytes)
	}
	return m.command(ctx, nil, nil, "cat-file", "blob", oid)
}

// blobs reads many blobs with one cat-file --batch process. Callers check
// each entry's tree size against MaxBlobBytes before requesting it.
func (m *Memory) blobs(ctx context.Context, want []entry) (map[string]string, error) {
	var input strings.Builder
	for _, e := range want {
		input.WriteString(e.oid + "\n")
	}
	out, err := m.command(ctx, []byte(input.String()), nil, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	contents := make(map[string]string, len(want))
	for _, e := range want {
		header, rest, ok := strings.Cut(out, "\n")
		var oid, kind string
		var size int64
		if !ok {
			return nil, errors.New("truncated memory blob batch")
		}
		if _, err = fmt.Sscan(header, &oid, &kind, &size); err != nil || oid != e.oid || kind != "blob" {
			return nil, errors.New("invalid memory blob batch record")
		}
		if size > MaxBlobBytes {
			return nil, fmt.Errorf("memory blob exceeds %d byte safety cap", MaxBlobBytes)
		}
		if int64(len(rest)) <= size || rest[size] != '\n' {
			return nil, errors.New("truncated memory blob batch")
		}
		contents[oid] = rest[:size]
		out = rest[size+1:]
	}
	if out != "" {
		return nil, errors.New("unexpected memory blob batch output")
	}
	return contents, nil
}

// readBlobs visits files in order in size-bounded batches. A blob over the safety cap fails when its turn comes. use must
// clone what it keeps, or the whole batch output stays alive.
func (m *Memory) readBlobs(ctx context.Context, want []entry, use func(entry, string) error) error {
	for len(want) > 0 {
		if want[0].own != nil {
			if err := use(want[0], *want[0].own); err != nil {
				return err
			}
			want = want[1:]
			continue
		}
		n, size := 0, int64(0)
		for n < min(len(want), blobBatchFiles) && want[n].own == nil && want[n].size <= MaxBlobBytes && size+want[n].size <= blobBatchBytes {
			size += want[n].size
			n++
		}
		if n == 0 {
			return fmt.Errorf("memory blob exceeds %d byte safety cap", MaxBlobBytes)
		}
		contents, err := m.blobs(ctx, want[:n])
		if err != nil {
			return err
		}
		for _, e := range want[:n] {
			if err = use(e, contents[e.oid]); err != nil {
				return err
			}
		}
		want = want[n:]
	}
	return nil
}

// snapshotAt reads root blobs and, in the same batch, the individually listed
// deferred files that fit the listing budget, keeping only their descriptions.
func (m *Memory) snapshotAt(ctx context.Context, revision string) (Snapshot, error) {
	m.cache.Lock()
	defer m.cache.Unlock()
	if m.cache.revision != revision {
		entries, err := m.entries(ctx, revision)
		if err != nil {
			return Snapshot{}, err
		}
		// Blobs are content-addressed: keep those still present in the new tree.
		blobs, descriptions := map[string]string{}, map[string]string{}
		for _, e := range entries {
			if content, ok := m.cache.blobs[e.oid]; ok {
				blobs[e.oid] = content
			}
			if description, ok := m.cache.descriptions[e.oid]; ok {
				descriptions[e.oid] = description
			}
		}
		m.cache.revision, m.cache.entries, m.cache.blobs, m.cache.descriptions = revision, entries, blobs, descriptions
	}
	var roots, nested, missing []entry
	for _, entry := range m.cache.entries {
		if strings.Contains(entry.path, "/") {
			nested = append(nested, entry)
			continue
		}
		roots = append(roots, entry)
		if _, ok := m.cache.blobs[entry.oid]; !ok {
			if entry.size > MaxBlobBytes {
				return Snapshot{}, fmt.Errorf("memory blob exceeds %d byte safety cap", MaxBlobBytes)
			}
			missing = append(missing, entry)
		}
	}
	lines := deferredLines(nested)
	rootsMissing := len(missing)
	// Clone cached strings below so a single hint cannot retain the whole batch.
	// Descriptions only shorten what fits, so the bare listing bounds the reads.
	budget := maxDeferredChars
	for _, line := range lines {
		if budget -= utf8.RuneCountInString(line.text); budget < 0 {
			break
		}
		if line.file == nil {
			continue
		}
		if _, ok := m.cache.descriptions[line.file.oid]; ok {
			continue
		}
		if line.file.size > utf8.UTFMax*MaxFileChars {
			m.cache.descriptions[line.file.oid] = ""
			continue
		}
		missing = append(missing, *line.file)
	}
	if len(missing) > 0 {
		read, err := m.blobs(ctx, missing)
		if err != nil {
			return Snapshot{}, err
		}
		for _, entry := range missing[:rootsMissing] {
			if err = validContent(entry.path, read[entry.oid]); err != nil {
				return Snapshot{}, err
			}
			m.cache.blobs[entry.oid] = strings.Clone(read[entry.oid])
		}
		// A deferred file never fails the snapshot; an invalid one has no description.
		for _, entry := range missing[rootsMissing:] {
			description := ""
			if validContent(entry.path, read[entry.oid]) == nil {
				description, _ = frontmatterDescription(read[entry.oid])
			}
			m.cache.descriptions[entry.oid] = strings.Clone(clipRunes(description, maxDeferredDescriptionChars))
		}
	}
	var text strings.Builder
	text.WriteString("# Committed agent memory\n")
	for _, entry := range roots {
		fmt.Fprintf(&text, "\n## %s\n\n%s\n", entry.path, m.cache.blobs[entry.oid])
		if utf8.RuneCountInString(text.String()) > MaxCoreChars {
			return Snapshot{}, fmt.Errorf("core memory exceeds %d characters", MaxCoreChars)
		}
	}
	if len(roots) == 0 {
		return Snapshot{}, errors.New("memory must contain root Markdown")
	}
	if len(nested) > 0 {
		text.WriteString("\n## Deferred memory (open directories with memory.list, files with memory.read)\n")
		budget := min(maxDeferredChars, MaxCoreChars-utf8.RuneCountInString(text.String())-100)
		for i, line := range lines {
			rendered := line.text
			if line.file != nil && m.cache.descriptions[line.file.oid] != "" {
				rendered = "- " + line.file.path + " — " + m.cache.descriptions[line.file.oid] + "\n"
			}
			if budget -= utf8.RuneCountInString(rendered); budget < 0 {
				fmt.Fprintf(&text, "- … %d more entries; open their directories with memory.list\n", len(lines)-i)
				break
			}
			text.WriteString(rendered)
		}
	}
	if utf8.RuneCountInString(text.String()) > MaxCoreChars {
		return Snapshot{}, fmt.Errorf("core memory exceeds %d characters", MaxCoreChars)
	}
	return Snapshot{Revision: revision, Text: text.String()}, nil
}

// Deferred memory is listed by directory so the snapshot does not grow with
// file count. Paths group under their directory cut to two levels (for example
// notes/2026/). A group of at most deferredFilesListed files lists each
// path, followed by its frontmatter description if it has one; a larger group
// is one line with its file count and the range of YYYY-MM-DD path segments,
// and memory.list opens it.
const (
	deferredFilesListed         = 10
	maxDeferredChars            = 8_000
	maxDeferredDescriptionChars = 120
)

// deferredLine is one bare listing line; file is set for an individually listed file.
type deferredLine struct {
	text string
	file *entry
}

func deferredLines(nested []entry) []deferredLine {
	groups := map[string][]*entry{}
	var keys []string
	for i := range nested {
		parts := strings.Split(nested[i].path, "/")
		dir := parts[:len(parts)-1]
		if len(dir) > 2 {
			dir = dir[:2]
		}
		key := strings.Join(dir, "/") + "/"
		if groups[key] == nil {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], &nested[i])
	}
	sort.Strings(keys)
	var lines []deferredLine
	for _, key := range keys {
		files := groups[key]
		if len(files) <= deferredFilesListed {
			for _, file := range files {
				lines = append(lines, deferredLine{"- " + file.path + "\n", file})
			}
			continue
		}
		first, last := "", ""
		for _, file := range files {
			for _, part := range strings.Split(strings.TrimSuffix(file.path, ".md"), "/") {
				if _, err := time.Parse(time.DateOnly, part); err != nil {
					continue
				}
				if first == "" || part < first {
					first = part
				}
				if part > last {
					last = part
				}
			}
		}
		line := fmt.Sprintf("- %s — %d files", key, len(files))
		if first != "" {
			line += ", " + first + " … " + last
		}
		lines = append(lines, deferredLine{line + "\n", nil})
	}
	return lines
}

// Read pins the current main SHA once. ReadAt supports an already pinned request.
func (m *Memory) Read(ctx context.Context, path string) (string, error) {
	sha, err := m.revision(ctx)
	if err != nil {
		return "", err
	}
	return m.ReadAt(ctx, sha, path)
}
func (m *Memory) ReadAt(ctx context.Context, revision, path string) (string, error) {
	return m.ReadView(ctx, Pinned(revision), path)
}

func (m *Memory) ReadView(ctx context.Context, view View, path string) (string, error) {
	if err := m.validateRepository(); err != nil {
		return "", err
	}
	if err := validPath(path); err != nil {
		return "", err
	}
	if err := m.validateRevision(ctx, view.revision); err != nil {
		return "", err
	}
	entries, err := view.entries(ctx, m)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.path == path {
			if entry.own != nil {
				return *entry.own, nil
			}
			content, err := m.blob(ctx, entry.oid)
			if err != nil {
				return "", err
			}
			if err = validContent(path, content); err != nil {
				return "", err
			}
			return content, nil
		}
	}
	if similar := similarPaths(entries, path); len(similar) > 0 {
		return "", fmt.Errorf("%w: %s (similar: %s)", os.ErrNotExist, path, strings.Join(similar, ", "))
	}
	return "", fmt.Errorf("%w: %s", os.ErrNotExist, path)
}

func (m *Memory) Write(ctx context.Context, path, content, message string) error {
	_, err := m.WriteAt(ctx, "", path, content, message)
	return err
}

// WriteAt rejects a stale base. Empty base means latest committed main under lock.
func (m *Memory) WriteAt(ctx context.Context, baseRevision, path, content, message string) (string, error) {
	if err := validPath(path); err != nil {
		return "", err
	}
	if err := validContent(path, content); err != nil {
		return "", err
	}
	if strings.TrimSpace(message) == "" || strings.ContainsRune(message, 0) || len(message) > 4096 {
		return "", errors.New("commit message must be nonempty and at most 4096 bytes")
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	current, err := m.revision(ctx)
	if err != nil {
		return "", err
	}
	if baseRevision != "" && baseRevision != current {
		return "", ErrConflict
	}
	return m.commit(ctx, current, map[string]string{path: content}, nil, message)
}

// CommitAt atomically writes files and removes existing paths on top of
// baseRevision. It is a host API for multi-file maintenance, not a model
// capability.
func (m *Memory) CommitAt(ctx context.Context, baseRevision string, files map[string]string, removals []string, message string) (string, error) {
	if strings.TrimSpace(message) == "" || strings.ContainsRune(message, 0) || len(message) > 4096 {
		return "", errors.New("commit message must be nonempty and at most 4096 bytes")
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	current, err := m.revision(ctx)
	if err != nil {
		return "", err
	}
	if baseRevision != current {
		return "", ErrConflict
	}
	entries, err := m.entries(ctx, current)
	if err != nil {
		return "", err
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.path] = true
	}
	for _, path := range removals {
		if err = validPath(path); err != nil {
			return "", err
		}
		if !present[path] {
			return "", fmt.Errorf("%w: %s", os.ErrNotExist, path)
		}
	}
	return m.commit(ctx, current, files, removals, message)
}

// commit publishes a single-parent commit on main by CAS; an empty parent is the root commit.
func (m *Memory) commit(ctx context.Context, parent string, files map[string]string, removals []string, message string) (string, error) {
	var parents []string
	if parent != "" {
		parents = []string{parent}
	}
	head, err := m.command(ctx, nil, nil, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(head) != branch {
		return "", errors.New("memory worktree must be on main for writes")
	}
	// Do not overwrite manual uncommitted edits, including untracked files.
	status, err := m.command(ctx, nil, nil, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(status) != "" {
		return "", errors.New("memory worktree has uncommitted changes; commit or discard them explicitly")
	}
	temp, err := os.CreateTemp(filepath.Join(m.root, ".git"), "stead-index-")
	if err != nil {
		return "", err
	}
	index := temp.Name()
	temp.Close()
	os.Remove(index)
	defer os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	if len(parents) > 0 {
		_, err = m.command(ctx, nil, env, "read-tree", parents[0])
	} else {
		_, err = m.command(ctx, nil, env, "read-tree", "--empty")
	}
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(files))
	for path := range files {
		names = append(names, path)
	}
	sort.Strings(names)
	for _, path := range names {
		if err = validPath(path); err != nil {
			return "", err
		}
		if err = validContent(path, files[path]); err != nil {
			return "", err
		}
		if err = m.checkFilePath(path); err != nil {
			return "", err
		}
		oid, e := m.command(ctx, []byte(files[path]), nil, "hash-object", "-w", "--stdin")
		if e != nil {
			return "", e
		}
		if _, err = m.command(ctx, nil, env, "update-index", "--add", "--cacheinfo", "100644", strings.TrimSpace(oid), path); err != nil {
			return "", err
		}
	}
	for _, path := range removals {
		if err = m.checkFilePath(path); err != nil {
			return "", err
		}
		if _, err = m.command(ctx, nil, env, "update-index", "--force-remove", "--", path); err != nil {
			return "", err
		}
	}
	tree, err := m.command(ctx, nil, env, "write-tree")
	if err != nil {
		return "", err
	}
	// Validate the candidate tree before publishing it.
	if _, err = m.snapshotAt(ctx, strings.TrimSpace(tree)); err != nil {
		return "", err
	}
	args := []string{"commit-tree", strings.TrimSpace(tree)}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	commit, err := m.command(ctx, []byte(message+"\n"), nil, args...)
	if err != nil {
		return "", err
	}
	expected := parent
	if expected == "" {
		expected = strings.Repeat("0", 40)
	}
	if _, err = m.command(ctx, nil, nil, "update-ref", branch, strings.TrimSpace(commit), expected); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		current, readErr := m.command(ctx, nil, nil, "for-each-ref", "--format=%(objectname)", branch)
		if readErr == nil && strings.TrimSpace(current) != parent {
			return "", fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return "", err
	}
	m.cache.Lock()
	m.cache.revision, m.cache.entries = "", nil
	m.cache.Unlock()
	// The committed SHA is authoritative. Sync only the files we own; no checkout
	// filters, hooks, or arbitrary worktree files are executed or overwritten.
	for _, path := range names {
		target := filepath.Join(m.root, filepath.FromSlash(path))
		if err = confinedDirectory(filepath.Dir(target), true); err != nil {
			return "", fmt.Errorf("memory committed but worktree sync failed: %w", err)
		}
		file, e := os.CreateTemp(filepath.Dir(target), ".stead-write-")
		if e != nil {
			return "", fmt.Errorf("memory committed but worktree sync failed: %w", e)
		}
		tempPath := file.Name()
		_, e = file.WriteString(files[path])
		if e == nil {
			e = file.Sync()
		}
		closeErr := file.Close()
		if e == nil {
			e = closeErr
		}
		if e == nil {
			e = os.Rename(tempPath, target)
		}
		os.Remove(tempPath)
		if e != nil {
			return "", fmt.Errorf("memory committed but worktree sync failed: %w", e)
		}
	}
	for _, path := range removals {
		if err = os.Remove(filepath.Join(m.root, filepath.FromSlash(path))); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("memory committed but deletion sync failed: %w", err)
		}
	}
	// Refresh index without invoking checkout/filter machinery.
	if _, err = m.command(ctx, nil, nil, "read-tree", strings.TrimSpace(commit)); err != nil {
		return "", fmt.Errorf("memory committed but index sync failed: %w", err)
	}
	return strings.TrimSpace(commit), nil
}
func (m *Memory) checkFilePath(path string) error {
	current := m.root
	parts := strings.Split(path, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink memory path: %s", path)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("non-directory in memory path: %s", path)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return fmt.Errorf("memory path is not a regular file: %s", path)
		}
	}
	return nil
}

// Match contains a committed Markdown file whose path or text matches a query.
type Match struct {
	Path string
	Text string
	// Next, set only on the last match of a page that has more, continues the
	// search with SearchPage.
	Next string `json:",omitempty"`
}

var errSearchPageFull = errors.New("memory search page full")

// Search pins one SHA and returns complete files, not snippets.
func (m *Memory) Search(ctx context.Context, query string) ([]Match, error) {
	sha, err := m.revision(ctx)
	if err != nil {
		return nil, err
	}
	return m.SearchAt(ctx, sha, query)
}

// SearchAt searches only a request's immutable memory revision. It fails
// visibly instead of returning one page of a longer result.
func (m *Memory) SearchAt(ctx context.Context, revision, query string) ([]Match, error) {
	matches, err := m.SearchPage(ctx, Pinned(revision), query, "")
	if err == nil && len(matches) > 0 && matches[len(matches)-1].Next != "" {
		return nil, errors.New("memory search result exceeds limit; narrow the query")
	}
	return matches, err
}

// SearchPage returns one bounded page of the files in view whose path or
// text contains query as one literal, case-insensitive substring, in tree
// order. next is "" or the Next of the previous page's last match, which binds
// the revision and the query.
func (m *Memory) SearchPage(ctx context.Context, view View, query, next string) ([]Match, error) {
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	if err := m.validateRevision(ctx, view.revision); err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || len(query) > 4096 {
		return nil, errors.New("search query must be nonempty and at most 4096 bytes")
	}
	entries, err := view.entries(ctx, m)
	if err != nil {
		return nil, err
	}
	// Keep the cursor fixed-size even for long paths and reserve its JSON overhead.
	cursor := func(path string) string {
		digest := sha256.Sum256([]byte(view.revision + view.last + "\x00" + query + "\x00" + path))
		return hex.EncodeToString(digest[:])
	}
	if next != "" {
		after := slices.IndexFunc(entries, func(e entry) bool { return cursor(e.path) == next })
		if after < 0 {
			return nil, errors.New("memory search next belongs to another query or memory revision; search again")
		}
		entries = entries[after+1:]
	}
	matches := []Match{}
	chars, size := 0, len(`[],"Next":""`)+2*sha256.Size
	err = m.readBlobs(ctx, entries, func(e entry, content string) error {
		if err := validContent(e.path, content); err != nil {
			return err
		}
		if !strings.Contains(strings.ToLower(e.path), query) && !strings.Contains(strings.ToLower(content), query) {
			return nil
		}
		match := Match{Path: e.path, Text: strings.Clone(content)}
		encoded, err := json.Marshal(match)
		if err != nil {
			return err
		}
		chars += utf8.RuneCountInString(content)
		size += len(encoded) + len(",")
		if len(matches) >= MaxSearchMatches || chars > MaxCoreChars || size > searchPageBytes {
			if len(matches) == 0 {
				return errors.New("memory search path and content exceed the page size")
			}
			last := &matches[len(matches)-1]
			last.Next = cursor(last.Path)
			return errSearchPageFull
		}
		matches = append(matches, match)
		return nil
	})
	if err != nil && !errors.Is(err, errSearchPageFull) {
		return nil, err
	}
	return matches, nil
}

// PathsAt lists validated committed paths without exposing their contents.
func (m *Memory) PathsAt(ctx context.Context, revision string) ([]string, error) {
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		return nil, err
	}
	entries, err := m.entries(ctx, revision)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, entry.path)
	}
	return paths, nil
}

// FileEditsAt maps every note at revision to the Unix time of the newest
// commit reachable from revision that changed it; zero when none did.
// It runs a fixed number of Git processes and reads no file contents.
func (m *Memory) FileEditsAt(ctx context.Context, revision string) (map[string]int64, error) {
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	if err := m.validateRevision(ctx, revision); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("memory revision: %w", os.ErrNotExist)
	}
	entries, err := m.entries(ctx, revision)
	if err != nil {
		return nil, err
	}
	edits := make(map[string]int64, len(entries))
	for _, entry := range entries {
		edits[entry.path] = 0
	}
	out, err := m.command(ctx, nil, nil, "log", "-z", "--name-only", "--no-renames", "--format=%x01%ct", revision, "--")
	if err != nil {
		return nil, err
	}
	var at int64
	for _, field := range strings.Split(out, "\x00") {
		field = strings.TrimPrefix(field, "\n")
		if commit, ok := strings.CutPrefix(field, "\x01"); ok {
			if at, err = strconv.ParseInt(commit, 10, 64); err != nil {
				return nil, errors.New("invalid memory commit time")
			}
			continue
		}
		if last, ok := edits[field]; ok && last == 0 {
			edits[field] = at
		}
	}
	return edits, nil
}

func (m *Memory) Delete(ctx context.Context, path, message string) error {
	_, err := m.DeleteAt(ctx, "", path, message)
	return err
}
func (m *Memory) DeleteAt(ctx context.Context, baseRevision, path, message string) (string, error) {
	if err := validPath(path); err != nil {
		return "", err
	}
	if strings.TrimSpace(message) == "" || strings.ContainsRune(message, 0) || len(message) > 4096 {
		return "", errors.New("commit message must be nonempty and at most 4096 bytes")
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	current, err := m.revision(ctx)
	if err != nil {
		return "", err
	}
	if baseRevision != "" && baseRevision != current {
		return "", ErrConflict
	}
	if _, err = m.ReadAt(ctx, current, path); err != nil {
		// This is an existence check, not discovery: read hints may name
		// paths outside the caller's scope. Keep only the requested path.
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", os.ErrNotExist, path)
		}
		return "", err
	}
	return m.commit(ctx, current, nil, []string{path}, message)
}

// Memory repositories are self-contained, not linked worktrees or alternate
// object stores. This also prevents a malicious metadata symlink escaping root.
func (m *Memory) validateRepository() error {
	gitdir := filepath.Join(m.root, ".git")
	if err := confinedDirectory(gitdir, false); err != nil {
		return err
	}
	for _, relative := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
		if _, err := os.Lstat(filepath.Join(gitdir, relative)); err == nil {
			return fmt.Errorf("external memory Git storage is not allowed: %s", relative)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return filepath.WalkDir(gitdir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular Git metadata: %s", path)
		}
		return nil
	})
}

func (m *Memory) validateRevision(ctx context.Context, revision string) error {
	if err := revisionSyntax(revision); err != nil {
		return err
	}
	kind, err := m.command(ctx, nil, nil, "cat-file", "-t", revision)
	if err != nil {
		return err
	}
	if strings.TrimSpace(kind) != "commit" {
		return errors.New("memory revision must identify a commit")
	}
	return nil
}

func revisionSyntax(revision string) error {
	if len(revision) != 40 && len(revision) != 64 {
		return errors.New("memory read requires an immutable commit SHA")
	}
	for _, r := range revision {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return errors.New("invalid commit SHA")
		}
	}
	return nil
}
