package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestViewAppliesOwnFilesOnly(t *testing.T) {
	ctx := context.Background()
	m, err := Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"notes/keep.md": "# Keep\n", "notes/gone.md": "# Gone\n"} {
		if err = m.Write(ctx, path, content, "seed"); err != nil {
			t.Fatal(err)
		}
	}
	base, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Write(ctx, "notes/foreign.md", "# Foreign\n", "other writer"); err != nil {
		t.Fatal(err)
	}
	pinned := Pinned(base)
	view := pinned.Wrote("c1", "notes/own.md", "# Own token\n").Deleted("c2", "notes/gone.md")
	if view.LastCommit() != "c2" || view.Revision() != base || pinned.LastCommit() != "" || len(pinned.own) != 0 {
		t.Fatalf("view identity: %+v from %+v", view, pinned)
	}
	if got, err := m.ReadView(ctx, view, "notes/own.md"); err != nil || got != "# Own token\n" {
		t.Fatalf("own read: %q %v", got, err)
	}
	for _, path := range []string{"notes/gone.md", "notes/foreign.md"} {
		if _, err := m.ReadView(ctx, view, path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s visible: %v", path, err)
		}
	}
	listing, err := m.ListView(ctx, view, "notes")
	if err != nil || listing.Total != 2 {
		t.Fatalf("listing: %+v %v", listing, err)
	}
	if paths := []string{listing.Entries[0].Path, listing.Entries[1].Path}; !slices.Contains(paths, "notes/own.md") || !slices.Contains(paths, "notes/keep.md") {
		t.Fatalf("listing paths: %v", paths)
	}
	matches, err := m.SearchPage(ctx, view, "token", "")
	if err != nil || len(matches) != 1 || matches[0].Path != "notes/own.md" {
		t.Fatalf("search: %+v %v", matches, err)
	}
}
