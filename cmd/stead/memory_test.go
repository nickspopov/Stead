package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

func TestMemoryDropDreamsIsolatedHome(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "memory")
	m, err := memory.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"deferred/dreams/2026-11-26/a.md": "a\n", "deferred/dreams/b/archive.md": "b\n", "deferred/dreamsheet.md": "keep\n"}
	if _, err = m.CommitAt(ctx, s.Revision, files, nil, "fixture"); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"dreaming/a", "dreaming/b", "dreamingX", "model/a"} {
		if err = db.PutState(ctx, key, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before := commitCount(t, root)
	var out bytes.Buffer
	if err = memoryCommandIO(ctx, []string{"drop-dreams", "--home", home}, &out, &out); err != nil || !strings.HasPrefix(out.String(), "removed 2 files under deferred/dreams/") || !strings.HasSuffix(out.String(), "deleted 2 dreaming state keys\n") {
		t.Fatalf("%v %s", err, out.String())
	}
	if got := commitCount(t, root); got != before+1 {
		t.Fatalf("want one commit, got %d", got-before)
	}
	after, err := m.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := m.PathsAt(ctx, after.Revision)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if strings.HasPrefix(path, "deferred/dreams/") {
			t.Fatalf("left %s", path)
		}
	}
	if !strings.Contains(strings.Join(paths, ","), "deferred/dreamsheet.md") {
		t.Fatalf("removed a sibling: %v", paths)
	}
	db, err = store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for key, want := range map[string]bool{"dreaming/a": false, "dreaming/b": false, "dreamingX": true, "model/a": true} {
		if raw, err := db.GetState(ctx, key); err != nil || (raw != nil) != want {
			t.Fatalf("%s: %s %v", key, raw, err)
		}
	}
	// A second run is a no-op without a commit.
	out.Reset()
	if err = memoryCommandIO(ctx, []string{"drop-dreams", "--home", home}, &out, &out); err != nil || !strings.HasPrefix(out.String(), "removed 0 files") || commitCount(t, root) != before+1 {
		t.Fatalf("rerun: %v %s", err, out.String())
	}
	if err = memoryCommandIO(ctx, []string{"drop-dreams", "--home", ""}, &out, &out); err == nil {
		t.Fatal("empty --home accepted")
	}
}

func commitCount(t *testing.T, dir string) int {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-list", "--count", "main").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}
