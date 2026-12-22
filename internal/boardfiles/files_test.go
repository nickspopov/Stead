package boardfiles

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func allowed(change func() error) error { return change() }

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// granted returns a folder "notes" with a secret beside it, and its policy.
func granted(t *testing.T) (dir string, policy Policy, open *Folder) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy = Policy{Home: filepath.Join(base, "home"), Protected: []string{filepath.Join(base, "home", "stead")}}
	dir = filepath.Join(base, "home", "docs", "notes")
	write(t, filepath.Join(base, "home", "stead", "config.json"), "secret")
	write(t, filepath.Join(base, "home", "docs", "secret.txt"), "secret")
	write(t, filepath.Join(dir, "a.md"), "alpha one\nsecond line")
	resolved, identity, err := policy.Resolve(dir)
	if err != nil || resolved != dir {
		t.Fatal(resolved, err)
	}
	if open, err = policy.Open(dir, identity); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { open.Close() })
	return dir, policy, open
}

func TestFoldersThatCannotBeGranted(t *testing.T) {
	dir, policy, _ := granted(t)
	home := policy.Home
	for _, sub := range []string{".hidden/notes", "stead/agents/a", "docs/.git", "docs/tail "} {
		if err := os.MkdirAll(filepath.Join(home, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, "docs", "link")
	if err := os.Symlink(policy.Protected[0], link); err != nil {
		t.Fatal(err)
	}
	refused := []string{"/", home, filepath.Dir(home), filepath.Join(home, "stead"), filepath.Join(home, "stead/agents/a"), link,
		filepath.Join(home, ".hidden/notes"), filepath.Join(home, "docs/.git"), filepath.Join(dir, "a.md"), filepath.Join(home, "missing"), "docs", "", filepath.Join(home, "docs", "tail ")}
	if _, err := os.Stat(filepath.Join(home, "STEAD")); err == nil { // the file system ignores letter case
		refused = append(refused, filepath.Join(home, "STEAD"), strings.ToUpper(home))
	}
	if _, err := os.Stat("/System/Volumes/Data"); err == nil {
		refused = append(refused, "/System/Volumes/Data", "/System/Volumes", "/System/Volumes/Data"+dir)
	}
	for _, folder := range refused {
		if got, _, err := policy.Resolve(folder); err == nil {
			t.Errorf("%q granted as %q", folder, got)
		}
	}
	// A folder around a Stead home elsewhere.
	policy.Protected = append(policy.Protected, filepath.Join(dir, "deep", "agent"))
	write(t, filepath.Join(dir, "deep", "agent", "config.json"), "x")
	if _, _, err := policy.Resolve(filepath.Join(dir, "deep")); err == nil {
		t.Error("a folder that contains a Stead home was granted")
	}
	// The request is for the folder a symlink leads to.
	notes := filepath.Join(home, "notes-link")
	if err := os.Symlink(dir, notes); err != nil {
		t.Fatal(err)
	}
	if got, _, err := (Policy{Home: home}).Resolve(notes); err != nil || got != dir {
		t.Error(got, err)
	}
}

func TestGrantedPathMustStayTheSameFolder(t *testing.T) {
	dir, policy, f := granted(t)
	identity := f.identity
	read, err := f.Read("a.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	// Another folder with the same path, and one that moved while it was open.
	write(t, filepath.Join(dir, "a.md"), "another folder")
	if _, err := policy.Open(dir, identity); code(err) != Unavailable {
		t.Fatalf("a replaced folder: %v", err)
	}
	if _, err := f.Read("a.md"); code(err) != Unavailable {
		t.Errorf("read in a moved folder: %v", err)
	}
	if _, err := f.Write("a.md", "x", read.Version, allowed); code(err) != Unavailable {
		t.Errorf("write in a moved folder: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Open(dir, identity); code(err) != Unavailable {
		t.Fatal(err)
	}
	if err := os.Symlink(policy.Protected[0], dir); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Open(dir, identity); code(err) != Unavailable || strings.Contains(err.Error(), dir) {
		t.Fatal(err)
	}
	// Stead data that appears below a granted folder later is out of reach.
	os.Remove(dir)
	write(t, filepath.Join(dir, "agent", "config.json"), "x")
	policy.Protected = []string{filepath.Join(dir, "agent")}
	if _, err := policy.Open(dir, identity); code(err) != Unavailable {
		t.Fatal(err)
	}
}

func TestPathsCannotLeaveTheFolder(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(dir, ".env"), "secret")
	write(t, filepath.Join(dir, ".git", "config"), "secret")
	write(t, filepath.Join(dir, "sub", "b.md"), "beta")
	for link, target := range map[string]string{"out.txt": "../secret.txt", "up": "..", "env.txt": ".env", "git": ".git", "in.md": "a.md", "insub": "sub", "abs": "/etc"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{"", ".", "..", "../secret.txt", "sub/../../secret.txt", "sub/../a.md", "/etc/hosts", dir + "/a.md", "./a.md", "sub//b.md", "a.md/", ".env", ".git/config",
		"\u200c.git/config", "\ufeff.env", "a\x00.md", "a\n.md", "out.txt", "up/secret.txt", "env.txt", "git/config", "in.md", "insub/b.md", "abs/hosts", "pipe", "sub",
		strings.Repeat("a/", 40) + "a", strings.Repeat("a", 2000)}
	for _, path := range paths {
		if got, err := f.Read(path); err == nil {
			t.Errorf("read %q: %+v", path, got)
		}
		if _, err := f.Remove(path, version([]byte("secret")), allowed); err == nil {
			t.Errorf("removed %q", path)
		}
		if _, err := f.Write(path, "x", version([]byte("secret")), allowed); err == nil {
			t.Errorf("wrote %q", path)
		}
		if _, err := f.Rename("a.md", path, version([]byte("alpha one\nsecond line")), allowed); err == nil {
			t.Errorf("renamed to %q", path)
		}
		if _, err := f.Create(path, "x", allowed); err == nil {
			t.Errorf("created %q", path)
		}
	}
	for path, reason := range map[string]string{"in.md": "symlink", "insub/b.md": "symlink", ".env": "hidden", "sub/.x/y.md": "hidden", "../secret.txt": "relative"} {
		if _, err := f.Read(path); code(err) != Invalid || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v, want a reason with %q", path, err, reason)
		}
	}
	if _, err := f.Create("up/new.txt", "x", allowed); err == nil {
		t.Error("created through a symlink")
	}
	list, err := f.List(context.Background(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Type+":"+e.Path)
	}
	if want := []string{"file:a.md", "folder:sub", "file:sub/b.md"}; !slices.Equal(names, want) || list.Truncated {
		t.Errorf("list %v %v", names, list.Truncated)
	}
	if found, err := f.Search(context.Background(), "secret"); err != nil || len(found.Matches) != 0 {
		t.Errorf("search %+v %v", found, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "..", "secret.txt")); string(data) != "secret" {
		t.Errorf("outside file changed: %q", data)
	}
}

// Another process swaps a folder with a symlink out of the grant all the time.
func TestSwappedFolderNeverLeadsOutside(t *testing.T) {
	dir, _, f := granted(t)
	outside := filepath.Join(filepath.Dir(dir), "outside")
	write(t, filepath.Join(outside, "x.md"), "secret")
	write(t, filepath.Join(dir, "real", "x.md"), "inside")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			os.Rename(filepath.Join(dir, "real"), sub)
			os.Rename(sub, filepath.Join(dir, "real"))
			os.Rename(link, sub)
			os.Rename(sub, link)
		}
	}()
	for i := range 1000 {
		if got, err := f.Read("sub/x.md"); err == nil && got.Text != "inside" {
			t.Errorf("read %q", got.Text)
		}
		if i%20 == 0 { // a write waits for the disk
			f.Create(fmt.Sprintf("sub/n%d.md", i), "n", allowed)
		}
		if found, _ := f.Search(context.Background(), "secret"); len(found.Matches) != 0 {
			t.Errorf("search %+v", found)
		}
		if t.Failed() {
			break
		}
	}
	stop.Store(true)
	<-done
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 1 {
		t.Errorf("outside has %d entries, %v", len(entries), err)
	}
}

func TestChangesNeedTheVersionAndKeepPermissions(t *testing.T) {
	dir, _, f := granted(t)
	path := filepath.Join(dir, "a.md")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	read, err := f.Read("a.md")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := f.Write("a.md", "two", read.Version, allowed)
	if err != nil || saved.Version == read.Version {
		t.Fatal(saved, err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", info.Mode())
	}
	for name, err := range map[string]error{
		"write":  second(f.Write("a.md", "three", read.Version, allowed)),
		"rename": second(f.Rename("a.md", "b.md", read.Version, allowed)),
		"remove": second(f.Remove("a.md", read.Version, allowed)),
	} {
		if code(err) != Conflict {
			t.Errorf("%s with an old version: %v", name, err)
		}
	}
	if _, err = f.Write("a.md", "x", "", allowed); code(err) != Invalid {
		t.Error(err)
	}
	// The file changes between the first check and the commit.
	_, err = f.Write("a.md", "three", saved.Version, func(change func() error) error {
		write(t, path, "someone else")
		return change()
	})
	if data, _ := os.ReadFile(path); code(err) != Conflict || string(data) != "someone else" {
		t.Errorf("%v %q", err, data)
	}
	read, _ = f.Read("a.md")
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if _, err = f.Write("a.md", "x", read.Version, allowed); code(err) != Unavailable {
			t.Errorf("a read-only file was replaced: %v", err)
		}
	}
	if _, err = f.Create("a.md", "x", allowed); code(err) != Exists {
		t.Error(err)
	}
	created, err := f.Create("new/deep/c.md", "gamma", allowed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Rename("new/deep/c.md", "a.md", created.Version, allowed); code(err) != Exists {
		t.Error(err)
	}
	if _, err = f.Rename("new/deep/c.md", "other/C.md", created.Version, allowed); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Rename("other/C.md", "other/c.md", created.Version, allowed); err != nil {
		t.Errorf("letter case only: %v", err)
	}
	if got, err := f.Read("other/c.md"); err != nil || got.Text != "gamma" || got.Version != created.Version {
		t.Error(got, err)
	}
	if _, err = f.Remove("other/c.md", created.Version, allowed); err != nil {
		t.Error(err)
	}
	refused := errors.New("revoked")
	if _, err = f.Create("late.md", "x", func(func() error) error { return &Error{NoAccess, refused.Error()} }); code(err) != NoAccess {
		t.Error(err)
	}
	filepath.WalkDir(dir, func(path string, _ os.DirEntry, _ error) error {
		if strings.Contains(path, ".tmp") || strings.HasSuffix(path, "late.md") {
			t.Errorf("left behind: %s", path)
		}
		return nil
	})
}

// Another program saves or moves things between the slow part of a change and its last step.
func TestNothingElseIsOverwrittenOrWrittenOutside(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(dir, "sub", "b.md"), "beta")
	between := func(do func()) Commit {
		return func(change func() error) error { do(); return change() }
	}
	if _, err := f.Create("new.md", "mine", between(func() { write(t, filepath.Join(dir, "new.md"), "theirs") })); code(err) != Exists {
		t.Errorf("create over a new file: %v", err)
	}
	a := version([]byte("alpha one\nsecond line"))
	if _, err := f.Rename("a.md", "to.md", a, between(func() { write(t, filepath.Join(dir, "to.md"), "theirs") })); code(err) != Exists {
		t.Errorf("rename over a new file: %v", err)
	}
	for _, name := range []string{"new.md", "to.md"} {
		if data, _ := os.ReadFile(filepath.Join(dir, name)); string(data) != "theirs" {
			t.Errorf("%s has %q", name, data)
		}
	}
	outside := filepath.Join(filepath.Dir(dir), "moved")
	_, err := f.Write("sub/b.md", "mine", version([]byte("beta")), between(func() {
		if err := os.Rename(filepath.Join(dir, "sub"), outside); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "sub", "b.md"), "beta")
	}))
	if code(err) != Conflict {
		t.Errorf("write after its folder moved away: %v", err)
	}
	for _, path := range []string{filepath.Join(outside, "b.md"), filepath.Join(dir, "sub", "b.md")} {
		if data, _ := os.ReadFile(path); string(data) != "beta" {
			t.Errorf("%s has %q", path, data)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Errorf("left outside: %v", entries)
	}
}

// A folder that moves away while it is walked takes its new content out of reach.
func TestAWalkNoticesAFolderThatMovedAway(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(dir, "sub", "b.md"), "beta")
	outside := filepath.Join(filepath.Dir(dir), "moved")
	// To the end, cut short by a limit, and cut short by the time.
	for _, end := range []error{nil, errStop, context.DeadlineExceeded} {
		_, err := f.walk(context.Background(), "", true, func(_ *os.Root, path string, _ fs.FileInfo) error {
			if path != "sub/b.md" {
				return nil
			}
			if err := os.Rename(filepath.Join(dir, "sub"), outside); err != nil {
				t.Fatal(err)
			}
			return end
		})
		if !errors.Is(err, errMoved) {
			t.Errorf("a walk that ends with %v: %v", end, err)
		}
		if err := os.Rename(outside, filepath.Join(dir, "sub")); err != nil {
			t.Fatal(err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

func TestTextAndBounds(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(dir, "binary.md"), "a\xff alpha")
	write(t, filepath.Join(dir, "nul.md"), "alpha\x00")
	write(t, filepath.Join(dir, "big.md"), strings.Repeat("alpha ", MaxFileBytes/6+1))
	for path, want := range map[string]string{"binary.md": NotText, "nul.md": NotText, "big.md": TooLarge, "none.md": NotFound, "none/x.md": NotFound, "a.md/x": NotFound} {
		if _, err := f.Read(path); code(err) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := f.Create("x.md", strings.Repeat("a", MaxFileBytes+1), allowed); code(err) != TooLarge {
		t.Error(err)
	}
	if _, err := f.Create("full.md", strings.Repeat("a", MaxFileBytes), allowed); err != nil {
		t.Error(err)
	}
	found, err := f.Search(context.Background(), `"second line" alpha`)
	if err != nil || len(found.Matches) != 1 || found.Matches[0].Path != "a.md" || len(found.Matches[0].Terms) != 2 || found.Matches[0].Lines[0] != (Line{1, "alpha one"}) || found.Truncated {
		t.Errorf("search %+v %v", found, err)
	}
	for _, query := range []string{" ", "a b c d e f g h i j k l m n o p q"} {
		if _, err := f.Search(context.Background(), query); code(err) != Invalid {
			t.Errorf("%q: %v", query, err)
		}
	}
	write(t, filepath.Join(dir, "long.md"), "needle"+strings.Repeat(" ", maxSearchFile))
	if found, err := f.Search(context.Background(), "needle"); err != nil || len(found.Matches) != 0 {
		t.Errorf("a file over the search limit: %+v %v", found, err)
	}
	for i := range maxListEntries {
		write(t, filepath.Join(dir, "many", fmt.Sprintf("%d.md", i)), "")
	}
	list, err := f.List(context.Background(), "", true)
	if err != nil || len(list.Entries) != maxListEntries || !list.Truncated {
		t.Errorf("list of %d entries, truncated %v, %v", len(list.Entries), list.Truncated, err)
	}
	if list, err = f.List(context.Background(), "many", false); err != nil || len(list.Entries) != maxListEntries || list.Truncated || list.Entries[0].Path != "many/0.md" {
		t.Errorf("full list: %d %v %v", len(list.Entries), list.Truncated, err)
	}
}
