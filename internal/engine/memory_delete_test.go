package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
)

func TestMemoryDeleteMissingGivesNoHints(t *testing.T) {
	e, root := memoryListEngine(t)
	ctx := context.Background()
	files := map[string]string{
		"public/missing.md": "# Public candidate\n",
		"public/delete.md":  "# Delete me\n",
	}
	memoryListCommit(t, root, files, "2030-01-01T00:00:00Z")
	before, err := e.Memory.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertUnchanged := func(t *testing.T) {
		t.Helper()
		after, err := e.Memory.Snapshot(ctx)
		if err != nil || after != before {
			t.Fatalf("failed delete changed committed memory: before=%+v after=%+v err=%v", before, after, err)
		}
		for path, want := range files {
			got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
			if err != nil || string(got) != want {
				t.Errorf("failed delete changed worktree file %s: %q %v", path, got, err)
			}
		}
	}
	for name, requestCtx := range map[string]context.Context{
		"current": ctx,
		"pinned":  context.WithValue(ctx, memoryPinKey{}, &memoryPin{view: memory.Pinned(before.Revision)}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.capability(requestCtx, "owner", "memory.delete", json.RawMessage(`{"path":"missing.md"}`))
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected wrapped not-exist, got %v", err)
			}
			// Delete is an existence check, not a discovery API: no hints at all.
			if want := os.ErrNotExist.Error() + ": missing.md"; err.Error() != want {
				t.Errorf("delete error = %q, want %q", err, want)
			}
			assertUnchanged(t)
		})
	}
	// Stale-base conflicts still take precedence over existence checks.
	if _, err := e.Memory.DeleteAt(ctx, strings.Repeat("0", 40), "missing.md", "stale delete"); !errors.Is(err, memory.ErrConflict) {
		t.Errorf("stale delete lost CAS conflict: %v", err)
	}
	assertUnchanged(t)
	if _, err := e.capability(ctx, "owner", "memory.delete", json.RawMessage(`{"path":"public/delete.md"}`)); err != nil {
		t.Fatal(err)
	}
	after, err := e.Memory.Snapshot(ctx)
	if err != nil || after.Revision == before.Revision {
		t.Fatalf("successful public delete did not commit: %+v %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(root, "public/delete.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted public worktree file still exists: %v", err)
	}
	for path, want := range files {
		if path == "public/delete.md" {
			continue
		}
		got, err := e.Memory.ReadAt(ctx, after.Revision, path)
		if err != nil || got != want {
			t.Errorf("public delete changed other committed file %s: %q %v", path, got, err)
		}
	}
}
