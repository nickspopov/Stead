package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func fresh(t *testing.T) *Memory {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Open(filepath.Join(dir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}
func mustSnapshot(t *testing.T, m *Memory) Snapshot {
	t.Helper()
	s, err := m.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestCleanInitAndReopen(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	first := mustSnapshot(t, m)
	for _, want := range []string{"MEMORY.md", "persona.md", "human.md", "No personal facts", "working-style.md", "Commit or push only when asked"} {
		if !strings.Contains(first.Text, want) {
			t.Fatalf("missing %q", want)
		}
	}
	// The commit sha stays out of the model-visible text so commits that leave the text unchanged keep the prompt cache.
	if first.Revision == "" || strings.Contains(first.Text, first.Revision) {
		t.Fatalf("snapshot text carries the revision %q:\n%s", first.Revision, first.Text)
	}
	author, err := m.command(ctx, nil, nil, "show", "-s", "--format=%an <%ae>", first.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(author) != "Stead <stead@localhost>" {
		t.Fatal(author)
	}
	again, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	if err = again.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mustSnapshot(t, again); got != first {
		t.Fatal("idempotent initialization changed committed memory")
	}
}
func TestCommittedRootAndDeferredPinnedReads(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	old := mustSnapshot(t, m)
	if err := m.Write(ctx, "notes/topic.md", "# Topic\n\nDeferred secret detail\n", "Remember topic"); err != nil {
		t.Fatal(err)
	}
	newer := mustSnapshot(t, m)
	if !strings.Contains(newer.Text, "- notes/\n  - topic.md — Topic\n") || strings.Contains(newer.Text, "Deferred secret detail") {
		t.Fatal("deferred file was omitted or eagerly injected")
	}
	if _, err := m.ReadAt(ctx, old.Revision, "notes/topic.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old revision observed newer file: %v", err)
	}
	content, err := m.ReadAt(ctx, newer.Revision, "notes/topic.md")
	if err != nil || content != "# Topic\n\nDeferred secret detail\n" {
		t.Fatalf("%q %v", content, err)
	}
	if err = m.Write(ctx, "MEMORY.md", "# Updated\n\nNew durable core.\n", "Update core"); err != nil {
		t.Fatal(err)
	}
	latest := mustSnapshot(t, m)
	if !strings.Contains(latest.Text, "New durable core.") {
		t.Fatal(latest.Text)
	}
	pinned, err := m.ReadAt(ctx, old.Revision, "MEMORY.md")
	if err != nil || !strings.Contains(pinned, "new, clean Stead") {
		t.Fatalf("old snapshot was not stable: %q %v", pinned, err)
	}
	// Uncommitted edits never activate, and API writes never silently overwrite them.
	if err = os.WriteFile(filepath.Join(m.root, "MEMORY.md"), []byte("Uncommitted draft"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := mustSnapshot(t, m); got != latest {
		t.Fatal("uncommitted edit became active")
	}
	if err = m.Write(ctx, "human.md", "new", "must reject dirty worktree"); err == nil {
		t.Fatal("overwrote manual edits")
	}
}
func TestExternalMainCommitActivates(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(m.root, "extra.md"), []byte("# Explicit external commit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "add", "--", "extra.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "commit", "-m", "external memory edit"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mustSnapshot(t, m).Text, "# Explicit external commit") {
		t.Fatal("committed main did not activate")
	}
}
func TestRejectInvalidAndOversizedWithoutCommit(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	before := mustSnapshot(t, m)
	cases := []struct{ path, content string }{
		{"../escape.md", "x"}, {"/absolute.md", "x"}, {".git/evil.md", "x"}, {"notes/../evil.md", "x"}, {"notes\\evil.md", "x"}, {"notes/x.txt", "x"}, {"bad\nname.md", "x"}, {"big.md", strings.Repeat("x", MaxFileChars+1)}, {"bad.md", string([]byte{0xff})}, {"bad.md", "nul\x00text"},
	}
	for _, tc := range cases {
		if err := m.Write(ctx, tc.path, tc.content, "invalid write"); err == nil {
			t.Errorf("accepted %q", tc.path)
		}
	}
	if got := mustSnapshot(t, m); got != before {
		t.Fatal("invalid input changed main")
	}
	if err := m.Write(ctx, "one.md", strings.Repeat("1", MaxFileChars), "one"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "two.md", strings.Repeat("2", MaxFileChars), "two"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "three.md", strings.Repeat("3", MaxFileChars), "three"); err != nil {
		t.Fatal(err)
	}
	base := mustSnapshot(t, m)
	if err := m.Write(ctx, "four.md", strings.Repeat("4", MaxFileChars), "exceeds core"); err == nil {
		t.Fatal("accepted oversized core")
	}
	if got := mustSnapshot(t, m); got != base {
		t.Fatal("oversized candidate activated")
	}
}
func TestInvalidCommittedCoreFailsVisibly(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(m.root, "MEMORY.md"), []byte(strings.Repeat("x", MaxFileChars+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "add", "--", "MEMORY.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "commit", "-m", "invalid external edit"); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := m.Snapshot(ctx); err == nil || snapshot.Text != "" {
		t.Fatal("invalid committed memory must fail, not truncate")
	}
}
func TestCASAndConcurrentWriters(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	initial := mustSnapshot(t, m)
	other, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.WriteAt(ctx, initial.Revision, "a.md", "A\n", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err = other.WriteAt(ctx, initial.Revision, "b.md", "B\n", "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected stale conflict: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			handle, e := Open(m.root)
			if e == nil {
				e = handle.Write(ctx, fmt.Sprintf("parallel/%d.md", i), fmt.Sprintf("entry %d\n", i), "parallel write")
			}
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	for i := 0; i < 6; i++ {
		if _, err = m.Read(ctx, fmt.Sprintf("parallel/%d.md", i)); err != nil {
			t.Error(err)
		}
	}
}
func TestSymlinksAndPathConfinement(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(m.root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "escape/pwn.md", "bad", "must fail"); err == nil {
		t.Fatal("followed symlink")
	}
	if _, err := Open(filepath.Join(m.root, "escape", "new")); err == nil {
		t.Fatal("opened symlink ancestor")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwn.md")); !os.IsNotExist(err) {
		t.Fatal("wrote outside memory")
	}
	os.Remove(filepath.Join(m.root, "escape"))
	if err := os.Symlink(outside, filepath.Join(m.root, "symlink.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "add", "--", "symlink.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "commit", "-m", "hostile symlink"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(ctx); err == nil {
		t.Fatal("accepted committed symlink")
	}
}
func TestCanceledLockAndGitEnvironment(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	unlock, err := m.lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = m.Write(canceled, "cancel.md", "x", "cancel"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation not respected: %v", err)
	}
	// Inherited Git selectors cannot redirect the repository or author identity.
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "wrong")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", "/invalid")
	_ = mustSnapshot(t, m)
}
func TestInitRefusesExistingUnrelatedFiles(t *testing.T) {
	path := t.TempDir()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(canonical, "private.md"), []byte("do not import"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := Open(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err == nil {
		t.Fatal("imported preexisting memory")
	}
}

func TestUnicodeLimitsDeleteAndSearch(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	unicode := strings.Repeat("ω", MaxFileChars)
	if err := m.Write(ctx, "unicode.md", unicode, "Unicode character limit"); err != nil {
		t.Fatalf("Unicode counted as bytes: %v", err)
	}
	if err := m.Write(ctx, "oversize.md", unicode+"ω", "over Unicode limit"); err == nil {
		t.Fatal("accepted too many characters")
	}
	if err := m.Write(ctx, "deferred/topic.md", "# Topic\n\nA durable Zebra fact.\n", "Add searchable deferred topic"); err != nil {
		t.Fatal(err)
	}
	matches, err := m.Search(ctx, "zEbRa")
	if err != nil || len(matches) != 1 || matches[0].Path != "deferred/topic.md" {
		t.Fatalf("search: %+v %v", matches, err)
	}
	old := mustSnapshot(t, m)
	if _, err = m.DeleteAt(ctx, strings.Repeat("0", 40), "deferred/topic.md", "stale delete"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = m.Delete(ctx, "deferred/topic.md", "Remove topic"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Read(ctx, "deferred/topic.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err = m.ReadAt(ctx, old.Revision, "deferred/topic.md"); err != nil {
		t.Fatal("delete mutated old snapshot", err)
	}
	if err = m.Delete(ctx, "../outside.md", "bad"); err == nil {
		t.Fatal("accepted outside delete")
	}
	if err = m.Delete(ctx, "missing.md", "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, path := range []string{"MEMORY.md", "persona.md", "human.md", "working-style.md"} {
		if err = m.Delete(ctx, path, "remove root"); err != nil {
			t.Fatal(err)
		}
	}
	if err = m.Delete(ctx, "unicode.md", "remove last root"); err == nil {
		t.Fatal("activated empty core")
	}
}
func TestGitConfigAndHookIsolation(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "hook-executed")
	hook := filepath.Join(m.root, ".git", "hooks", "post-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// An inherited selector and author cannot override the explicit repository.
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "Wrong Author")
	t.Setenv("GIT_AUTHOR_EMAIL", "wrong@example.com")
	outside := t.TempDir()
	if _, err := m.command(ctx, nil, nil, "config", "core.worktree", outside); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "safe.md", "safe\n", "safe commit"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("Git hook executed")
	}
	if _, err := os.Stat(filepath.Join(outside, "safe.md")); !os.IsNotExist(err) {
		t.Fatal("local worktree config redirected write")
	}
	author, err := m.command(ctx, nil, nil, "show", "-s", "--format=%an <%ae>", "main")
	if err != nil || strings.TrimSpace(author) != "Stead <stead@localhost>" {
		t.Fatalf("%q %v", author, err)
	}
}
func TestRejectGitMetadataSymlinksAndAlternates(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(m.root, ".git", "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(ctx); err == nil {
		t.Fatal("accepted metadata symlink")
	}
	os.Remove(filepath.Join(m.root, ".git", "linked"))
	path := filepath.Join(m.root, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(path, []byte(outside+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(ctx); err == nil {
		t.Fatal("accepted external object store")
	}
}
func TestNativeTempAliasAndRejectRootSymlink(t *testing.T) {
	raw := t.TempDir()
	m, err := Open(filepath.Join(raw, "native"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(raw, "linked-root")
	if err = os.Symlink(m.root, link); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(link); err == nil {
		t.Fatal("accepted root symlink")
	}
}

func TestSearchPinsAndBoundsResults(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	initial := mustSnapshot(t, m)
	if err := m.Write(ctx, "later.md", "OnlyLaterNeedle\n", "later"); err != nil {
		t.Fatal(err)
	}
	matches, err := m.SearchAt(ctx, initial.Revision, "OnlyLaterNeedle")
	if err != nil || len(matches) != 0 {
		t.Fatalf("mixed search revision: %v %v", matches, err)
	}
	if _, err = m.Search(ctx, ""); err == nil {
		t.Fatal("accepted empty query")
	}
	for i := 0; i < 4; i++ {
		if err = m.Write(ctx, fmt.Sprintf("deferred/%d.md", i), "commonneedle"+strings.Repeat("x", MaxFileChars-12), "search limit"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = m.Search(ctx, "commonneedle"); err == nil {
		t.Fatal("silently truncated oversized search output")
	}
	tree, err := m.command(ctx, nil, nil, "rev-parse", "main^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.ReadAt(ctx, strings.TrimSpace(tree), "MEMORY.md"); err == nil {
		t.Fatal("accepted a tree in place of commit")
	}
}

func TestMainBranchRemainsActivationSource(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	before := mustSnapshot(t, m)
	if _, err := m.command(ctx, nil, nil, "branch", "side"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.command(ctx, nil, nil, "symbolic-ref", "HEAD", "refs/heads/side"); err != nil {
		t.Fatal(err)
	}
	if got := mustSnapshot(t, m); got != before {
		t.Fatal("HEAD became a hidden activation selector")
	}
	if err := m.Write(ctx, "side.md", "not active", "must reject side branch"); err == nil {
		t.Fatal("wrote against a non-main worktree")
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
