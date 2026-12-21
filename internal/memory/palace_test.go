package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDescribeContent(t *testing.T) {
	cases := []struct{ name, content, want string }{
		{"frontmatter", "---\nname: x\ndescription: Owner profile facts\n---\n# Body\n", "Owner profile facts"},
		{"heading", "# Release notes\n\nText.\n", "Release notes"},
		{"prose", "\n\nSome durable fact line.\n- item\n", "Some durable fact line."},
		{"skip markup", "# \n- bullet\n| table |\nReal prose here.\n", "Real prose here."},
		{"wrapped item", "- item\n  wrapped tail\n", ""},
		{"crlf", "---\r\nname: x\r\ndescription: Read first\r\n---\r\n", "Read first"},
		{"code block", "```sh\n# comment\nmake run\n```\nRun it.\n", "Run it."},
		{"empty", "---\nname: x\n---\n- only a list\n| table |\n", ""},
	}
	for _, tc := range cases {
		if got := describeContent(tc.content); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	long := strings.Repeat("x", maxDescriptionChars+50)
	if got := describeContent(long); len([]rune(got)) != maxDescriptionChars || !strings.HasSuffix(got, "...") {
		t.Errorf("truncation: runes=%d", len([]rune(got)))
	}
}

func TestListAtBrowsesDirectories(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	writes := []struct{ path, content string }{
		{"projects/MEMORY.md", "# Projects\n\nWork streams and codebases.\n"},
		{"projects/stead.md", "---\ndescription: Stead development\n---\n# Stead\n\nFacts.\n"},
		{"projects/fintech.md", "# Fintech\n\nCurrent employer project.\n"},
		{"notes/topic.md", "# Topic\n\nA note.\n"},
	}
	for _, w := range writes {
		if err := m.Write(ctx, w.path, w.content, "seed "+w.path); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := mustSnapshot(t, m)

	root, err := m.ListAt(ctx, snapshot.Revision, "")
	if err != nil {
		t.Fatal(err)
	}
	if root.Total == 0 || root.Index == "" { // root MEMORY.md is the init seed
		t.Fatalf("root listing: total=%d index=%q", root.Total, root.Index)
	}
	var projectsDir, notesDir *ListEntry
	for i := range root.Entries {
		e := &root.Entries[i]
		if e.Path == "projects/" && e.Directory {
			projectsDir = e
		}
		if e.Path == "notes/" && e.Directory {
			notesDir = e
		}
		if e.Directory && !strings.HasSuffix(e.Path, "/") {
			t.Errorf("directory without slash suffix: %q", e.Path)
		}
		if e.LastEdited == 0 {
			t.Errorf("no commit time for %q", e.Path)
		}
	}
	if projectsDir == nil || notesDir == nil {
		t.Fatalf("missing directory entries: %+v", root.Entries)
	}
	if projectsDir.Description != "Work streams and codebases." {
		t.Errorf("directory description from index prose: %q", projectsDir.Description)
	}
	for i := 1; i < len(root.Entries); i++ {
		if root.Entries[i-1].LastEdited < root.Entries[i].LastEdited {
			t.Error("entries not most-recently-edited first")
		}
	}

	listing, err := m.ListAt(ctx, snapshot.Revision, "projects")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listing.Index, "Work streams and codebases.") {
		t.Fatalf("index not surfaced: %q", listing.Index)
	}
	if listing.Total != 2 || len(listing.Entries) != 2 {
		t.Fatalf("want 2 entries, got %+v", listing.Entries)
	}
	byPath := map[string]ListEntry{}
	for _, e := range listing.Entries {
		byPath[e.Path] = e
		if e.Directory {
			t.Errorf("nested dir leaked into flat file listing: %q", e.Path)
		}
	}
	if byPath["projects/stead.md"].Description != "Stead development" {
		t.Errorf("frontmatter description: %q", byPath["projects/stead.md"].Description)
	}
	if byPath["projects/fintech.md"].Description != "Fintech" {
		t.Errorf("heading description: %q", byPath["projects/fintech.md"].Description)
	}
}

func TestListAtPinningAndValidation(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "notes/a.md", "# A\n", "seed a"); err != nil {
		t.Fatal(err)
	}
	old := mustSnapshot(t, m)
	if err := m.Write(ctx, "notes/b.md", "# B\n", "seed b"); err != nil {
		t.Fatal(err)
	}
	pinned, err := m.ListAt(ctx, old.Revision, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Total != 1 || pinned.Entries[0].Path != "notes/a.md" {
		t.Fatalf("old revision observed newer file: %+v", pinned.Entries)
	}
	// The deferred-memory snapshot prints directories with a trailing slash.
	slashed, err := m.ListAt(ctx, old.Revision, "notes/")
	if err != nil || slashed.Dir != "notes" || slashed.Total != 1 {
		t.Fatalf("trailing slash: %+v %v", slashed, err)
	}
	for _, dir := range []string{"../x", "/abs", "notes//", "a//b", ".git", "notes/.hidden"} {
		if _, err = m.ListAt(ctx, old.Revision, dir); err == nil {
			t.Errorf("accepted invalid directory %q", dir)
		}
	}
	if _, err = m.ListAt(ctx, old.Revision, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory: %v", err)
	}
}

func TestReadAtSuggestsSimilarPaths(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "projects/stead.md", "# Stead\n", "seed"); err != nil {
		t.Fatal(err)
	}
	_, err := m.Read(ctx, "stead.md")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want not-exist, got %v", err)
	}
	if !strings.Contains(err.Error(), "projects/stead.md") {
		t.Fatalf("missing suggestion: %v", err)
	}
	if _, err = m.Read(ctx, "nothing-like-this.md"); !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "similar") {
		t.Fatalf("unexpected suggestion: %v", err)
	}
}

func TestListAtPinnedDescriptions(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	path := "deferred/notes/topic.md"
	if err := m.Write(ctx, path, "# Offline testing environment\n", "synthetic fixture"); err != nil {
		t.Fatal(err)
	}
	pinned := mustSnapshot(t, m)
	if err := m.Write(ctx, path, "# Later topic\n", "update synthetic fixture"); err != nil {
		t.Fatal(err)
	}
	listing, err := m.ListAt(ctx, pinned.Revision, "deferred/notes")
	if err != nil {
		t.Fatal(err)
	}
	if listing.Total != 1 || len(listing.Entries) != 1 || listing.Entries[0].Path != path ||
		listing.Entries[0].Description != "Offline testing environment" {
		t.Fatalf("pinned listing: %+v", listing)
	}
}

func TestListAtRequiresShownFilesButNotDirectoryHints(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	commitRaw(t, m, map[string]string{
		"nul/MEMORY.md":  "# Broken\x00\n",
		"nul/a.md":       "# A\n",
		"huge/MEMORY.md": strings.Repeat("x", MaxBlobBytes+1),
		"huge/a.md":      "# A\n",
		"good/MEMORY.md": "# Good\n",
		"bad/a.md":       "# Bad\x00\n",
		"big/a.md":       strings.Repeat("x", MaxBlobBytes+1),
	})
	revision, err := m.revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	root, err := m.ListAt(ctx, revision, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range root.Entries {
		got[e.Path] = e.Description
	}
	want := map[string]string{"nul/": "", "huge/": "", "good/": "Good", "bad/": "", "big/": ""}
	for path, description := range want {
		if d, ok := got[path]; !ok || d != description {
			t.Errorf("%s: description %q (listed %v), want %q", path, d, ok, description)
		}
	}
	if _, err = m.ListAt(ctx, revision, "nul"); err == nil {
		t.Error("listed a directory with an invalid index")
	}
	if _, err = m.ListAt(ctx, revision, "bad"); err == nil || !strings.Contains(err.Error(), "bad/a.md") {
		t.Errorf("invalid shown file: %v", err)
	}
	if _, err = m.ListAt(ctx, revision, "big"); err == nil || !strings.Contains(err.Error(), "safety cap") {
		t.Errorf("oversized shown file: %v", err)
	}
}

// commitRaw commits files as given, bypassing Write validation.
func commitRaw(tb testing.TB, m *Memory, files map[string]string) {
	tb.Helper()
	for path, content := range files {
		target := filepath.Join(m.root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			tb.Fatal(err)
		}
	}
	ctx := context.Background()
	if _, err := m.command(ctx, nil, nil, "add", "-A"); err != nil {
		tb.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "-c", "maintenance.auto=false", "commit", "-m", "raw fixture"); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkListAt50Files(b *testing.B) {
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	m, err := Open(filepath.Join(dir, "memory"))
	if err != nil {
		b.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		b.Fatal(err)
	}
	files := map[string]string{"notes/MEMORY.md": "# Notes\n"}
	for i := 0; i < MaxListEntries; i++ {
		files[fmt.Sprintf("notes/file-%d.md", i)] = fmt.Sprintf("# File %d\n\n%s", i, strings.Repeat("line\n", 40))
	}
	commitRaw(b, m, files)
	revision, err := m.revision(ctx)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if listing, err := m.ListAt(ctx, revision, "notes"); err != nil || len(listing.Entries) != MaxListEntries {
			b.Fatalf("listing: %d entries, %v", len(listing.Entries), err)
		}
	}
}
