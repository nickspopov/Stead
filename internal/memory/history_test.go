package memory

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestHistoryAtPagesVersionsOfOneFile(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	steps := []struct{ path, content, message string }{
		{"notes/a.md", "# A\none\n", "add a"},
		{"other.md", "# O\n", "add other"},
		{"notes/a.md", "# A\none\ntwo\n", "extend a\n\nwith a body"},
		{"notes/a.md", "# A\nthree\n", "rewrite a"},
	}
	for _, s := range steps {
		if err := m.Write(ctx, s.path, s.content, s.message); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Delete(ctx, "notes/a.md", "drop a"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "notes/a.md", "# A\nback\n", "restore a"); err != nil {
		t.Fatal(err)
	}
	pin := mustSnapshot(t, m)
	all, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range all.Versions {
		got = append(got, v.Change+":"+v.Message)
		if v.Author != "Stead" || v.Time == 0 || v.Parent == "" || len(v.Commit) != 40 {
			t.Fatalf("version %+v", v)
		}
	}
	want := []string{"added:restore a", "deleted:drop a", "modified:rewrite a", "modified:extend a\n\nwith a body", "added:add a"}
	if strings.Join(got, "|") != strings.Join(want, "|") || all.Next != 0 || all.Versions[0].Commit != pin.Revision {
		t.Fatalf("history %q next %d", got, all.Next)
	}
	page, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", 0, 2)
	if err != nil || len(page.Versions) != 2 || page.Next != 2 {
		t.Fatalf("first page %+v %v", page, err)
	}
	rest, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", page.Next, 2)
	if err != nil || len(rest.Versions) != 2 || rest.Next != 4 || rest.Versions[0].Message != "rewrite a" {
		t.Fatalf("second page %+v %v", rest, err)
	}
	last, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", 4, 2)
	if err != nil || len(last.Versions) != 1 || last.Next != 0 {
		t.Fatalf("last page %+v %v", last, err)
	}
	// A later commit does not move a pinned page.
	if err := m.Write(ctx, "notes/a.md", "# A\nlater\n", "later"); err != nil {
		t.Fatal(err)
	}
	again, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", 2, 2)
	if err != nil || again.Versions[0].Commit != rest.Versions[0].Commit {
		t.Fatalf("pinned page moved: %+v %v", again, err)
	}
	for _, limit := range []int{0, MaxHistoryVersions + 1} {
		if _, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", 0, limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	if _, err := m.HistoryAt(ctx, pin.Revision, "notes/a.md", -1, 5); err == nil {
		t.Fatal("negative offset accepted")
	}
	// A file of the root commit (written by Init) starts with "added".
	index, err := m.HistoryAt(ctx, pin.Revision, "MEMORY.md", 0, 100)
	if err != nil || len(index.Versions) == 0 || index.Versions[len(index.Versions)-1].Change != "added" || index.Versions[len(index.Versions)-1].Parent != "" {
		t.Fatalf("root history %+v %v", index, err)
	}
}

func TestVersionAtPairsWithFirstParent(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	for _, s := range []struct{ content, message string }{{"# A\none\n", "add"}, {"# A\ntwo\n", "edit"}} {
		if err := m.Write(ctx, "a.md", s.content, s.message); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Delete(ctx, "a.md", "drop"); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, "a.md", "# A\nthree\n", "readd"); err != nil {
		t.Fatal(err)
	}
	pin := mustSnapshot(t, m)
	h, err := m.HistoryAt(ctx, pin.Revision, "a.md", 0, 10)
	if err != nil || len(h.Versions) != 4 {
		t.Fatalf("history %+v %v", h, err)
	}
	text := func(s *string) string {
		if s == nil {
			return "<absent>"
		}
		return *s
	}
	cases := []struct{ current, previous string }{
		{"# A\nthree\n", "<absent>"},
		{"<absent>", "# A\ntwo\n"},
		{"# A\ntwo\n", "# A\none\n"},
		{"# A\none\n", "<absent>"},
	}
	for i, c := range cases {
		pair, err := m.VersionAt(ctx, pin.Revision, h.Versions[i].Commit, "a.md")
		if err != nil {
			t.Fatal(err)
		}
		if text(pair.Current.Content) != c.current || pair.Previous == nil || text(pair.Previous.Content) != c.previous || pair.Previous.Commit != h.Versions[i].Parent {
			t.Fatalf("version %d: %+v", i, pair)
		}
	}
	// The root commit has no previous side.
	root, err := m.command(ctx, nil, nil, "rev-list", "--max-parents=0", pin.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := m.VersionAt(ctx, pin.Revision, strings.TrimSpace(root), "a.md")
	if err != nil || pair.Previous != nil || pair.Current.Content != nil || pair.Current.Commit != strings.TrimSpace(root) {
		t.Fatalf("root pair %+v %v", pair, err)
	}
}

func TestHistoryRefusesUnreachableAndInvalidInput(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "a.md", "# A\n", "add"); err != nil {
		t.Fatal(err)
	}
	pin := mustSnapshot(t, m)
	// A dangling commit with the same tree: present in the object store, not on main.
	dangling, err := m.command(ctx, []byte("dangling\n"), nil, "commit-tree", pin.Revision+"^{tree}", "-p", pin.Revision)
	if err != nil {
		t.Fatal(err)
	}
	dangling = strings.TrimSpace(dangling)
	if _, err := m.HistoryAt(ctx, dangling, "a.md", 0, 5); !errors.Is(err, ErrHistoryScope) {
		t.Fatalf("dangling revision: %v", err)
	}
	if _, err := m.VersionAt(ctx, pin.Revision, dangling, "a.md"); !errors.Is(err, ErrHistoryScope) {
		t.Fatalf("dangling commit: %v", err)
	}
	if _, err := m.VersionAt(ctx, dangling, pin.Revision, "a.md"); !errors.Is(err, ErrHistoryScope) {
		t.Fatalf("dangling pin: %v", err)
	}
	// A revision main no longer reaches after a rewrite is refused too.
	if err := m.Write(ctx, "a.md", "# A\nnew\n", "edit"); err != nil {
		t.Fatal(err)
	}
	dropped := mustSnapshot(t, m).Revision
	if _, err := m.command(ctx, nil, nil, "update-ref", branch, pin.Revision, dropped); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HistoryAt(ctx, dropped, "a.md", 0, 5); !errors.Is(err, ErrHistoryScope) {
		t.Fatalf("rewritten revision: %v", err)
	}
	if _, err := m.HistoryAt(ctx, pin.Revision, "missing.md", 0, 5); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	for _, path := range []string{"", "../a.md", "/a.md", ".git/config", "a.txt", "dir", ":(glob)*.md", "a.md\n" + pin.Revision + ":a.md"} {
		if _, err := m.HistoryAt(ctx, pin.Revision, path, 0, 5); err == nil {
			t.Fatalf("path %q accepted", path)
		}
		if _, err := m.VersionAt(ctx, pin.Revision, pin.Revision, path); err == nil {
			t.Fatalf("version path %q accepted", path)
		}
	}
	for _, rev := range []string{"", "HEAD", "main", pin.Revision[:7], strings.ToUpper(pin.Revision), pin.Revision + "^"} {
		if _, err := m.HistoryAt(ctx, rev, "a.md", 0, 5); err == nil {
			t.Fatalf("revision %q accepted", rev)
		}
		if _, err := m.VersionAt(ctx, pin.Revision, rev, "a.md"); err == nil {
			t.Fatalf("commit %q accepted", rev)
		}
	}
}

func TestHistoryAuthorNameOnlyAndCleanMessage(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "a.md", "# A\n", "add"); err != nil {
		t.Fatal(err)
	}
	base := mustSnapshot(t, m).Revision
	blob, err := m.command(ctx, []byte("# A\nby hand\n"), nil, "hash-object", "-w", "--stdin")
	if err != nil {
		t.Fatal(err)
	}
	index := []string{"GIT_INDEX_FILE=" + t.TempDir() + "/index"}
	if _, err = m.command(ctx, nil, index, "read-tree", base); err != nil {
		t.Fatal(err)
	}
	if _, err = m.command(ctx, nil, index, "update-index", "--cacheinfo", "100644", strings.TrimSpace(blob), "a.md"); err != nil {
		t.Fatal(err)
	}
	tree, err := m.command(ctx, nil, index, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	author := []string{"GIT_AUTHOR_NAME=Owner Name", "GIT_AUTHOR_EMAIL=owner@example.com"}
	commit, err := m.command(ctx, []byte("manual\x1b[31m edit\n\nwhy\n"), author, "commit-tree", strings.TrimSpace(tree), "-p", base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.command(ctx, nil, nil, "update-ref", branch, strings.TrimSpace(commit), base); err != nil {
		t.Fatal(err)
	}
	h, err := m.HistoryAt(ctx, strings.TrimSpace(commit), "a.md", 0, 5)
	if err != nil || len(h.Versions) != 2 {
		t.Fatalf("history %+v %v", h, err)
	}
	v := h.Versions[0]
	if v.Author != "Owner Name" || v.Message != "manual[31m edit\n\nwhy" || strings.Contains(v.Author, "@") {
		t.Fatalf("version %+v", v)
	}
}

func TestHistoryAtPagesLongHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 66 commits")
	}
	m := fresh(t)
	ctx := context.Background()
	const n = 60
	for i := range n {
		if err := m.Write(ctx, "log.md", "# Log\n"+strings.Repeat("line\n", i+1), "entry"); err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			if err := m.Write(ctx, "other.md", "# O\n"+strings.Repeat("x", i), "noise"); err != nil {
				t.Fatal(err)
			}
		}
	}
	pin := mustSnapshot(t, m)
	seen, offset, pages := map[string]bool{}, 0, 0
	for {
		page, err := m.HistoryAt(ctx, pin.Revision, "log.md", offset, 25)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, v := range page.Versions {
			if seen[v.Commit] || v.Message != "entry" {
				t.Fatalf("page %d version %+v repeated or foreign", pages, v)
			}
			seen[v.Commit] = true
		}
		if page.Next == 0 {
			break
		}
		offset = page.Next
	}
	if len(seen) != n || pages != 3 {
		t.Fatalf("%d versions in %d pages", len(seen), pages)
	}
}

// commitTree publishes a commit on main whose path has mode and content,
// as an external Git writer could, bypassing Write's validation.
func commitTree(t *testing.T, m *Memory, path, mode, content, message string) string {
	t.Helper()
	ctx := context.Background()
	// Snapshot would refuse a main whose tree holds an executable: read the ref.
	base, err := m.revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := m.command(ctx, []byte(content), nil, "hash-object", "-w", "--stdin")
	if err != nil {
		t.Fatal(err)
	}
	index := []string{"GIT_INDEX_FILE=" + t.TempDir() + "/index"}
	if _, err = m.command(ctx, nil, index, "read-tree", base); err != nil {
		t.Fatal(err)
	}
	if _, err = m.command(ctx, nil, index, "update-index", "--add", "--cacheinfo", mode, strings.TrimSpace(blob), path); err != nil {
		t.Fatal(err)
	}
	tree, err := m.command(ctx, nil, index, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	commit, err := m.command(ctx, []byte(message+"\n"), nil, "commit-tree", strings.TrimSpace(tree), "-p", base)
	if err != nil {
		t.Fatal(err)
	}
	commit = strings.TrimSpace(commit)
	if _, err = m.command(ctx, nil, nil, "update-ref", branch, commit, base); err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestHistoryRefusesExecutableAndSymlinkVersions(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "a.md", "# A\n", "add"); err != nil {
		t.Fatal(err)
	}
	added := mustSnapshot(t, m).Revision
	executable := commitTree(t, m, "a.md", "100755", "# A\nexecutable\n", "make executable")
	// While the pin itself holds an executable, history is refused outright.
	if _, err := m.HistoryAt(ctx, executable, "a.md", 0, 10); err == nil || !strings.Contains(err.Error(), "regular non-executable") {
		t.Fatalf("executable pin: %v", err)
	}
	if _, err := m.VersionAt(ctx, executable, executable, "a.md"); err == nil {
		t.Fatal("executable pin version accepted")
	}
	symlink := commitTree(t, m, "a.md", "120000", "../../outside", "make symlink")
	if _, err := m.HistoryAt(ctx, symlink, "a.md", 0, 10); err == nil {
		t.Fatal("symlink pin accepted")
	}
	repaired := commitTree(t, m, "a.md", "100644", "# A\nregular\n", "repair")
	h, err := m.HistoryAt(ctx, repaired, "a.md", 0, 10)
	if err != nil || len(h.Versions) != 4 {
		t.Fatalf("repaired history %+v %v", h, err)
	}
	// Under the repaired pin, versions whose side is an executable or a symlink are refused...
	for _, c := range []string{executable, symlink, repaired} {
		if pair, err := m.VersionAt(ctx, repaired, c, "a.md"); err == nil || !strings.Contains(err.Error(), "regular non-executable") {
			t.Fatalf("version %s: %+v %v", c, pair, err)
		}
	}
	// ...while regular versions, with an absent previous side, still read.
	pair, err := m.VersionAt(ctx, repaired, added, "a.md")
	if err != nil || pair.Current.Content == nil || *pair.Current.Content != "# A\n" || pair.Previous == nil || pair.Previous.Content != nil {
		t.Fatalf("regular version %+v %v", pair, err)
	}
}

func TestHistoryOfPathStartingWithColon(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	for _, text := range []string{"# N\none\n", "# N\ntwo\n"} {
		if err := m.Write(ctx, ":notes.md", text, "edit :notes.md"); err != nil {
			t.Fatal(err)
		}
	}
	pin := mustSnapshot(t, m)
	h, err := m.HistoryAt(ctx, pin.Revision, ":notes.md", 0, 10)
	if err != nil || len(h.Versions) != 2 || h.Versions[0].Change != "modified" || h.Versions[1].Change != "added" {
		t.Fatalf("history %+v %v", h, err)
	}
	pair, err := m.VersionAt(ctx, pin.Revision, h.Versions[0].Commit, ":notes.md")
	if err != nil || *pair.Current.Content != "# N\ntwo\n" || *pair.Previous.Content != "# N\none\n" {
		t.Fatalf("pair %+v %v", pair, err)
	}
}
