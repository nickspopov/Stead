package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// countGit routes m's Git calls through a logging wrapper and returns a
// function that reports and resets the subcommand lines seen since the last call.
func countGit(t *testing.T, m *Memory) func() []string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "git.log")
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + m.git + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.git = wrapper
	return func() []string {
		data, _ := os.ReadFile(log)
		os.Remove(log)
		var calls []string
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			_, sub, _ := strings.Cut(line, "--work-tree="+m.root+" ")
			calls = append(calls, sub)
		}
		return calls
	}
}

func commitExternal(t *testing.T, m *Memory, path string, content []byte) {
	t.Helper()
	ctx := context.Background()
	target := filepath.Join(m.root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, content, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "add", "--", path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "commit", "-m", "external "+path); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotReadsBlobsInOneBatch(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	if err := m.Write(ctx, "notes/ok.md", "# Topic\n\ndeferred body\n", "nested"); err != nil {
		t.Fatal(err)
	}
	commitExternal(t, m, "notes/huge.md", []byte(strings.Repeat("x", MaxBlobBytes+1)))
	calls := countGit(t, m)
	cold, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	cold.git = m.git
	calls()
	s, err := cold.Snapshot(ctx)
	if err != nil {
		t.Fatal("an oversized nested file failed the snapshot", err)
	}
	if !strings.Contains(s.Text, "- notes/\n  - huge.md\n  - ok.md — Topic\n") || strings.Contains(s.Text, "deferred body") {
		t.Fatalf("nested files must be listed without their bodies:\n%s", s.Text)
	}
	got := calls()
	batches := 0
	for _, c := range got {
		if strings.HasPrefix(c, "cat-file --batch") {
			batches++
		} else if strings.HasPrefix(c, "cat-file") {
			t.Fatalf("unexpected per-blob read: %v", got)
		}
	}
	if batches != 1 || len(got) != 3 {
		t.Fatalf("cold snapshot should be rev-parse, ls-tree, one batch: %v", got)
	}
	if _, err = m.Read(ctx, "notes/huge.md"); err == nil {
		t.Fatal("read must still enforce the blob cap")
	}
	commitExternal(t, m, "huge.md", []byte(strings.Repeat("x", MaxBlobBytes+1)))
	calls()
	if _, err = m.Snapshot(ctx); err == nil || !strings.Contains(err.Error(), "safety cap") {
		t.Fatalf("oversized root blob must fail: %v", err)
	}
	for _, c := range calls() {
		if strings.HasPrefix(c, "cat-file") {
			t.Fatalf("oversized root must be rejected from tree size before reading: %v", c)
		}
	}
}

func TestSnapshotCacheHitAndInvalidation(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	calls := countGit(t, m)
	first := mustSnapshot(t, m)
	calls()
	if again := mustSnapshot(t, m); again != first {
		t.Fatal("cached snapshot differs")
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "rev-parse") {
		t.Fatalf("warm snapshot should only rev-parse: %v", got)
	}
	if _, err := m.WriteAt(ctx, first.Revision, "human.md", "# Human\n\nLikes tea.\n", "update human"); err != nil {
		t.Fatal(err)
	}
	second := mustSnapshot(t, m)
	if second.Revision == first.Revision || !strings.Contains(second.Text, "Likes tea.") || strings.Contains(second.Text, "No personal facts") {
		t.Fatalf("snapshot after WriteAt is stale:\n%s", second.Text)
	}
	commitExternal(t, m, "persona.md", []byte("# Persona\n\nExternal edit.\n"))
	third := mustSnapshot(t, m)
	if third.Revision == second.Revision || !strings.Contains(third.Text, "External edit.") || !strings.Contains(third.Text, "Likes tea.") {
		t.Fatalf("snapshot after external commit is stale:\n%s", third.Text)
	}
	calls()
	if _, err := m.command(ctx, nil, nil, "update-ref", branch, first.Revision); err != nil {
		t.Fatal(err)
	}
	if back := mustSnapshot(t, m); back != first {
		t.Fatal("snapshot after ref reset differs from the original revision")
	}
}

func TestBlobBatchParsesMultilineAndBinaryContent(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	contents := []string{
		"line one\nline two\n\n",
		"",
		"0123456789abcdef0123456789abcdef01234567 blob 3\nfake header inside content\n",
		"no trailing newline",
		"\r\n\t\x00\xff binary-ish \x01",
		"line one\nline two\n\n", // duplicate oid
		"ελληνικά ✓\n",
	}
	var want []entry
	for i, c := range contents {
		oid, err := m.command(ctx, []byte(c), nil, "hash-object", "-w", "--stdin")
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, entry{path: "x" + string(rune('a'+i)) + ".md", oid: strings.TrimSpace(oid), size: int64(len(c))})
	}
	got, err := m.blobs(ctx, want)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range want {
		if got[e.oid] != contents[i] {
			t.Fatalf("blob %d: got %q want %q", i, got[e.oid], contents[i])
		}
	}
	if _, err = m.blobs(ctx, []entry{{path: "missing.md", oid: strings.Repeat("0", len(want[0].oid))}}); err == nil {
		t.Fatal("missing object must fail")
	}
}
