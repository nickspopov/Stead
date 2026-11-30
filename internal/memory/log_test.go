package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLogAtPathLimitAndPin(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	for _, w := range []struct{ path, message string }{
		{"notes/a.md", "seed a\n\nbody line"}, {"other.md", "seed other"}, {"notes/b.md", "seed b"},
	} {
		if err := m.Write(ctx, w.path, "# X\n", w.message); err != nil {
			t.Fatal(err)
		}
	}
	pin := mustSnapshot(t, m)
	if err := m.Write(ctx, "notes/c.md", "# C\n", "seed c"); err != nil {
		t.Fatal(err)
	}
	notes, err := m.LogAt(ctx, pin.Revision, "notes", 20)
	if err != nil || len(notes) != 2 || notes[0].Message != "seed b" || notes[1].Message != "seed a\n\nbody line" {
		t.Fatalf("notes log = %+v, %v", notes, err)
	}
	if notes[0].Hash != pin.Revision {
		t.Fatalf("newest hash %s, want %s", notes[0].Hash, pin.Revision)
	}
	if _, err := time.Parse(time.RFC3339, notes[0].Time); err != nil {
		t.Fatalf("time %q: %v", notes[0].Time, err)
	}
	file, err := m.LogAt(ctx, pin.Revision, "other.md", 20)
	if err != nil || len(file) != 1 || file[0].Message != "seed other" {
		t.Fatalf("file log = %+v, %v", file, err)
	}
	all, err := m.LogAt(ctx, pin.Revision, "", 2)
	if err != nil || len(all) != 2 || all[1].Message != "seed other" {
		t.Fatalf("limited log = %+v, %v", all, err)
	}
	for _, limit := range []int{0, 51} {
		if _, err := m.LogAt(ctx, pin.Revision, "", limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	for _, path := range []string{"../x", "/abs", ".git"} {
		if _, err := m.LogAt(ctx, pin.Revision, path, 5); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("path %q: %v", path, err)
		}
	}
}

func TestLogAtLiteralPathAndClippedMessage(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	long := strings.Repeat("é", 400)
	if err := m.Write(ctx, "notes/a.md", "# A\n", long); err != nil {
		t.Fatal(err)
	}
	pin := mustSnapshot(t, m)
	all, err := m.LogAt(ctx, pin.Revision, "", 50)
	if err != nil || len(all) == 0 || len(all[0].Message) != 500 || !strings.HasPrefix(long, all[0].Message) {
		t.Fatalf("clipped log = %d bytes, %v", len(all[0].Message), err)
	}
	glob, err := m.LogAt(ctx, pin.Revision, ":(glob)**", 50)
	if err != nil || len(glob) != 0 {
		t.Fatalf("magic pathspec matched: %+v, %v", glob, err)
	}
}
