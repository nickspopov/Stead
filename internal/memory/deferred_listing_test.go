package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSnapshotListsDeferredDirectoriesNotFiles(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{}
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for i := range 480 {
		files[fmt.Sprintf("deferred/journal/%s/conv-%d.md", day.AddDate(0, 0, i%40).Format(time.DateOnly), i)] = "# Journal\n"
	}
	for i := range 15 {
		files[fmt.Sprintf("deferred/projects/p%d/notes.md", i)] = "project\n"
	}
	for i := range 5 {
		files[fmt.Sprintf("notes/n%d.md", i)] = "note\n"
	}
	base := mustSnapshot(t, m)
	if _, err := m.CommitAt(ctx, base.Revision, files, nil, "500 nested files"); err != nil {
		t.Fatal(err)
	}
	s := mustSnapshot(t, m)
	_, deferred, _ := strings.Cut(s.Text, "## Deferred memory")
	for _, want := range []string{
		"- deferred/journal/ — 480 files, 2026-10-01 … 2026-11-09\n",
		"- deferred/projects/ — 15 files\n",
		"- notes/n0.md\n", "- notes/n4.md\n",
	} {
		if !strings.Contains(deferred, want) {
			t.Fatalf("missing %q in:\n%s", want, deferred)
		}
	}
	if len(deferred) > 400 {
		t.Fatalf("deferred listing grew with file count (%d chars):\n%s", len(deferred), deferred)
	}
	// A directory copied from the listing, trailing slash included, opens.
	if listing, err := m.ListAt(ctx, s.Revision, "deferred/journal/"); err != nil || listing.Total != 40 {
		t.Fatalf("open listed directory: %+v %v", listing.Total, err)
	}
}

func TestSnapshotTruncatesManySmallDirectories(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{}
	// Long names exceed the listing budget with few files; commits cost two
	// Git processes per file.
	for i := range 100 {
		files[fmt.Sprintf("people/p%03d/%s.md", i, strings.Repeat("n", 100))] = "---\ndescription: " + strings.Repeat("d", 200) + "\n---\nfact\n"
	}
	base := mustSnapshot(t, m)
	if _, err := m.CommitAt(ctx, base.Revision, files, nil, "many directories"); err != nil {
		t.Fatal(err)
	}
	s := mustSnapshot(t, m)
	_, deferred, _ := strings.Cut(s.Text, "## Deferred memory")
	if !strings.Contains(deferred, "more entries; open their directories with memory.list") || utf8.RuneCountInString(deferred) > maxDeferredChars+200 ||
		!strings.Contains(deferred, ".md — "+strings.Repeat("d", maxDeferredDescriptionChars-3)+"...\n") {
		t.Fatalf("listing not bounded: %d chars", utf8.RuneCountInString(deferred))
	}
}

func TestCommitAtIsAtomicAndCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	base := mustSnapshot(t, m)
	next, err := m.CommitAt(ctx, base.Revision, map[string]string{"a/one.md": "1", "a/two.md": "2"}, nil, "add")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.CommitAt(ctx, base.Revision, map[string]string{"a/three.md": "3"}, nil, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if _, err = m.CommitAt(ctx, next, nil, []string{"a/missing.md"}, "remove"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing removal: %v", err)
	}
	last, err := m.CommitAt(ctx, next, map[string]string{"a/all.md": "1 2"}, []string{"a/one.md", "a/two.md"}, "roll")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := m.PathsAt(ctx, last)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths, ","); got != "MEMORY.md,a/all.md,human.md,persona.md,working-style.md" {
		t.Fatal(got)
	}
	if _, err = os.Stat(m.root + "/a/one.md"); !os.IsNotExist(err) {
		t.Fatalf("worktree not synced: %v", err)
	}
}
