package memory

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestFileEditsAt(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	commit := func(date string, files map[string]string, removals ...string) string {
		t.Helper()
		for path, content := range files {
			target := filepath.Join(m.root, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range removals {
			if err := os.Remove(filepath.Join(m.root, path)); err != nil {
				t.Fatal(err)
			}
		}
		env := []string{"GIT_COMMITTER_DATE=" + date + " +0000"}
		if _, err := m.command(ctx, nil, env, "add", "-A"); err != nil {
			t.Fatal(err)
		}
		if _, err := m.command(ctx, nil, env, "commit", "-q", "-m", "fixture"); err != nil {
			t.Fatal(err)
		}
		revision, err := m.revision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	first := commit("1000000000", map[string]string{"notes/a.md": "a\n", "notes/b.md": "b\n"})
	commit("1000000100", map[string]string{"notes/a.md": "a2\n"}, "notes/b.md")
	renamed := commit("1000000200", map[string]string{"notes/c.md": "a2\n"}, "notes/a.md")
	latest := commit("1000000300", map[string]string{"notes/b.md": "b again\n"})

	for revision, want := range map[string]map[string]int64{
		first:   {"notes/a.md": 1000000000, "notes/b.md": 1000000000},
		renamed: {"notes/c.md": 1000000200},
		latest:  {"notes/c.md": 1000000200, "notes/b.md": 1000000300},
	} {
		edits, err := m.FileEditsAt(ctx, revision)
		if err != nil {
			t.Fatal(err)
		}
		paths, err := m.PathsAt(ctx, revision)
		if err != nil {
			t.Fatal(err)
		}
		if len(edits) != len(paths) {
			t.Fatalf("%s: edits=%v, paths=%v", revision, edits, paths)
		}
		for _, path := range paths {
			edit, ok := edits[path]
			if expected, named := want[path]; named && edit != expected || !ok || edit == 0 {
				t.Fatalf("%s: %s edited at %d (present %v), want %d", revision, path, edit, ok, want[path])
			}
		}
	}
	// Each path keeps the time of its own last commit, not of the newest one.
	changes, err := m.ChangesAt(ctx, first, latest)
	if err != nil {
		t.Fatal(err)
	}
	last := map[string]int64{}
	for _, change := range changes.Files {
		last[change.Path] = change.CommittedNS / 1e9
	}
	if want := map[string]int64{"notes/a.md": 1000000200, "notes/b.md": 1000000300, "notes/c.md": 1000000200}; !maps.Equal(last, want) {
		t.Fatalf("last edits %v, want %v", last, want)
	}
	if _, err := m.FileEditsAt(ctx, "main"); err == nil {
		t.Fatal("a branch name must not be accepted as a revision")
	}
}
