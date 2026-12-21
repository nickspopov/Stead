package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func catalogOf(t *testing.T, m *Memory) string {
	t.Helper()
	_, catalog, _ := strings.Cut(mustSnapshot(t, m).Text, catalogHeader)
	return catalog
}

func TestCatalogShowsTheWholeTree(t *testing.T) {
	m := fresh(t)
	files := map[string]string{
		"notes/MEMORY.md":           "# Notes\n\n- a.md: a list item\n  wrapped onto a second line\n\nWorking notes by topic.\n",
		"notes/quoted.md":           "---\ndescription: \"Open when quoting\"\n---\n",
		"notes/heading.md":          "# A heading\n\nProse.\n",
		"notes/prose.md":            "Only prose.\n",
		"notes/list.md":             "- only a list\n",
		"notes/long.md":             "---\ndescription: " + strings.Repeat("é", 200) + "\n---\n",
		"notes-old/MEMORY.md":       "# Archive\n\n- list only\n",
		"work/2026/q4/plan/ship.md": "# Ship it\n",
		"work/2026/MEMORY.md":       "---\ndescription: Open for this year\n---\n# 2026\n\nProse.\n",
		// The same content describes a file and a directory differently.
		"twin/MEMORY.md": "# Twin\n\nTwin prose.\n",
		"twin/copy.md":   "# Twin\n\nTwin prose.\n",
		// Invalid files cannot be written through Write, but an external commit can hold them.
		"bad/MEMORY.md": "# NUL \x00\n",
		"bad/nul.md":    "# NUL \x00\n",
		"bad/wide.md":   "# Wide\n" + strings.Repeat("x", MaxFileChars),
		"bad/huge.md":   "# Huge\n" + strings.Repeat("x", MaxBlobBytes),
	}
	for i := range 11 {
		files[fmt.Sprintf("log/%02d.md", i)] = fmt.Sprintf("# Entry %d\n", i)
	}
	commitRaw(t, m, files)
	want := "- bad/\n  - huge.md\n  - nul.md\n  - wide.md\n- log/\n"
	for i := range 11 {
		want += fmt.Sprintf("  - %02d.md — Entry %d\n", i, i)
	}
	want += "- notes-old/ — Archive\n" +
		"- notes/ — Working notes by topic.\n" +
		"  - heading.md — A heading\n" +
		"  - list.md\n" +
		"  - long.md — " + strings.Repeat("é", maxCatalogDescriptionChars-3) + "...\n" +
		"  - prose.md — Only prose.\n" +
		"  - quoted.md — Open when quoting\n" +
		"- twin/ — Twin prose.\n" +
		"  - copy.md — Twin\n" +
		"- work/\n" +
		"- work/2026/ — Open for this year\n" +
		"- work/2026/q4/\n" +
		"- work/2026/q4/plan/\n" +
		"  - ship.md — Ship it\n"
	if got := catalogOf(t, m); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCatalogFoldsTheCostliestDirectoriesFirst(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{"big/MEMORY.md": "# Big\n", "big/deep/kept.md": "# Kept\n"}
	add := func(dir string, count int) {
		for i := range count {
			files[fmt.Sprintf("%s/%03d.md", dir, i)] = "---\ndescription: " + strings.Repeat("d", 100) + "\n---\n"
		}
	}
	// A file line costs 116 bytes, so 300 files exceed the budget and 240 fit.
	add("big", 100)
	add("equal-a", 60)
	add("equal-b", 60)
	add("small", 40)
	commitRaw(t, m, files)
	folded := func(name string) bool {
		return strings.Contains(catalogOf(t, m), "- "+name+"/ (")
	}
	got := catalogOf(t, m)
	if !strings.Contains(got, "- big/ (100 files) — Big\n- big/deep/\n  - kept.md — Kept\n- equal-a/\n  - 000.md — d") || folded("equal-a") || folded("equal-b") || folded("small") {
		t.Fatalf("only big/ should fold:\n%s", got)
	}

	// 270 more lines than fit: big/ and equal-a/ fold, their equal sibling stays.
	files = map[string]string{}
	add("small", 59)
	add("other", 59)
	add("third", 59)
	commitRaw(t, m, files)
	if !folded("big") || !folded("equal-a") || folded("equal-b") || folded("small") || folded("other") || folded("third") {
		t.Fatalf("equal costs should fold in path order:\n%s", catalogOf(t, m))
	}

	// The text depends on the revision, not on what this process read before.
	cold, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	warm := mustSnapshot(t, m)
	if mustSnapshot(t, cold) != warm {
		t.Fatal("a cold snapshot differs from a warm one")
	}
	if len(catalogHeader)+len(catalogOf(t, m)) > maxCatalogBytes {
		t.Fatal("catalog exceeds its budget")
	}
	if listing, err := m.ListAt(ctx, warm.Revision, "big/"); err != nil || listing.Total != 101 {
		t.Fatalf("open a folded directory: %d %v", listing.Total, err)
	}
}

func TestCatalogBoundsReadsAndDirectoryLines(t *testing.T) {
	m := fresh(t)
	files := map[string]string{}
	for i := range 3000 {
		files[fmt.Sprintf("log/entry-%04d.md", i)] = fmt.Sprintf("# Entry %d\n", i)
	}
	for i := range 700 {
		files[fmt.Sprintf("people/p%03d/%s.md", i, strings.Repeat("n", 40))] = fmt.Sprintf("# Person %d\n", i)
		files[fmt.Sprintf("people/p%03d/MEMORY.md", i)] = fmt.Sprintf("# About %d %s\n", i, strings.Repeat("d", 60))
	}
	commitRaw(t, m, files)
	requested := logBlobReads(t, m)
	got := catalogOf(t, m)
	if size := len(catalogHeader) + len(got); size > maxCatalogBytes || size < maxCatalogBytes-200 {
		t.Fatalf("catalog of %d bytes", size)
	}
	shown := strings.Count(got, "\n") - 1
	if !strings.HasPrefix(got, "- log/ (3000 files)\n- people/\n- people/p000/ (1 file) — About 0 d") ||
		!strings.HasSuffix(got, fmt.Sprintf("\n- … %d more directories; open them with memory.list\n", 702-shown)) {
		t.Fatalf("unexpected listing of %d directories:\n%s", shown, got)
	}
	// The budget bounds the reads: all of log/ and part of people/ stay unread.
	if reads := requested(); len(reads) >= 4+2*700 {
		t.Fatalf("%d blobs read", len(reads))
	}
}

func TestCatalogHasItsOwnBudget(t *testing.T) {
	m := fresh(t)
	files := map[string]string{}
	for i := range 3 {
		files[fmt.Sprintf("root-%d.md", i)] = strings.Repeat("r", MaxFileChars)
	}
	for i := range 200 {
		files[fmt.Sprintf("notes/%03d.md", i)] = "# " + strings.Repeat("h", 100) + "\n"
	}
	commitRaw(t, m, files)
	snapshot := mustSnapshot(t, m)
	if len(snapshot.Text) <= MaxCoreChars || !strings.Contains(snapshot.Text, "\n  - 199.md — hh") {
		t.Fatalf("full root memory shortened the catalog: %d bytes", len(snapshot.Text))
	}
}

// logBlobReads returns a function that lists the blobs read since this call.
func logBlobReads(t *testing.T, m *Memory) func() []string {
	t.Helper()
	requested := filepath.Join(t.TempDir(), "batch.log")
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \"$*\" in *\"cat-file --batch\"*) tee -a '" + requested + "' | '" + m.git + "' \"$@\"; exit $?;; esac\nexec '" + m.git + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.git = wrapper
	return func() []string {
		data, err := os.ReadFile(requested)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data))
	}
}

func TestCatalogReadsOnlyNewBlobs(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	for _, name := range []string{"a", "b", "c"} {
		if err := m.Write(ctx, "notes/"+name+".md", "---\ndescription: about "+name+"\n---\n", "add "+name); err != nil {
			t.Fatal(err)
		}
	}
	mustSnapshot(t, m)
	requested := logBlobReads(t, m)
	if err := m.Write(ctx, "notes/b.md", "---\ndescription: about b, revised\n---\n", "revise b"); err != nil {
		t.Fatal(err)
	}
	if got := catalogOf(t, m); got != "- notes/\n  - a.md — about a\n  - b.md — about b, revised\n  - c.md — about c\n" {
		t.Fatalf("unexpected listing:\n%s", got)
	}
	if reads := requested(); len(reads) != 1 {
		t.Fatalf("only the revised blob should be read once, got %v", reads)
	}
}
