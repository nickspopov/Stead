package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
)

func palaceHome(t *testing.T, files map[string]string) (string, *memory.Memory) {
	t.Helper()
	home := t.TempDir()
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for path, content := range files {
		if err = mem.Write(ctx, path, content, "test "+path); err != nil {
			t.Fatal(err)
		}
	}
	return home, mem
}

func runPalace(t *testing.T, args ...string) string {
	t.Helper()
	var out, diagnostic bytes.Buffer
	if err := palaceCommandIO(context.Background(), args, &out, &diagnostic); err != nil {
		t.Fatalf("%v: %s", err, diagnostic.String())
	}
	return strings.TrimSpace(out.String())
}

func TestPalaceRendersTreeIndexContentPrivately(t *testing.T) {
	home, mem := palaceHome(t, map[string]string{
		"projects/MEMORY.md":    "---\ndescription: Ενεργά έργα ιδιοκτήτη\n---\n# Έργα\n",
		"projects/stead.md":     "# Stead σχέδιο\n\nΑυτό είναι **σημαντικό** και *επείγον*, βλ. [έγγραφα](https://example.invalid/x).\n\n- στοιχείο ένα\n- `κώδικας <b>`\n\n<script>alert('memory')</script>\n<img src=x onerror=alert(1)>\n\n```\n</code></pre><script>evil()</script>\n```\n",
		"projects/deep/note.md": "Βαθιά σημείωση\n",
	})
	snapshot, err := mem.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	path := runPalace(t, "--home", home)
	if path != filepath.Join(home, "memory-palace.html") {
		t.Fatalf("default output path %q", path)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("output must be 0600: %v %v", info, err)
	}
	data, _ := os.ReadFile(path)
	page := string(data)
	for _, want := range []string{
		snapshot.Revision,
		`title="MEMORY.md"`, `title="persona.md"`, `title="projects/stead.md"`, `title="projects/MEMORY.md"`, `title="projects/deep/note.md"`,
		"Ενεργά έργα ιδιοκτήτη",
		"<h1>Stead σχέδιο</h1>",
		"<strong>σημαντικό</strong>", "<em>επείγον</em>", "έγγραφα (https://example.invalid/x)",
		"<li style=\"margin-left:0em\">στοιχείο ένα</li>", "<code>κώδικας &lt;b&gt;</code>",
		"&lt;script&gt;alert(&#39;memory&#39;)&lt;/script&gt;", "&lt;img src=x onerror=alert(1)&gt;",
		"&lt;/code&gt;&lt;/pre&gt;&lt;script&gt;evil()&lt;/script&gt;",
		"Search paths and descriptions",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"<script>alert", "<script>evil", "<img", "<link", " src=\"", "href="} {
		if strings.Contains(page, unwanted) {
			t.Errorf("page contains %q", unwanted)
		}
	}
	if strings.Count(page, "<script>") != 1 {
		t.Error("only the page's own inline script is allowed")
	}
	if strings.Index(page, `title="persona.md"`) > strings.Index(page, `title="projects/"`) {
		t.Error("root files must precede directories")
	}
	if _, err = os.Stat(filepath.Join(home, "memory", "memory-palace.html")); !os.IsNotExist(err) {
		t.Error("palace must not write into the memory repository")
	}
}

func TestPalaceOutReplacesWithPrivateFileAndRequiresMemory(t *testing.T) {
	home, _ := palaceHome(t, nil)
	out := filepath.Join(t.TempDir(), "view.html")
	if err := os.WriteFile(out, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := runPalace(t, "--home", home, "--out", out); got != out {
		t.Fatalf("output path %q", got)
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("existing output must become 0600: %v %v", info, err)
	}
	if err := os.MkdirAll(filepath.Join(home, "auth"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		filepath.Join(home, "memory", ".git", "HEAD"),
		filepath.Join(home, "memory", "view.html"),
		filepath.Join(home, "memory", ".git", "view.html"),
		filepath.Join(home, "MEMORY", "view.html"),
		filepath.Join(home, "Memory", ".GIT", "view.html"),
		filepath.Join(home, "AUTH", "view.html"),
		filepath.Join(home, "auth", "view.html"),
		filepath.Join(home, "state.sqlite"),
		filepath.Join(home, "view.html.txt"),
	} {
		if err := palaceCommandIO(context.Background(), []string{"--home", home, "--out", bad}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("--out %s must be refused", bad)
		}
		if _, err := os.Stat(bad); filepath.Base(bad) != "HEAD" && !os.IsNotExist(err) {
			t.Errorf("%s must not be written", bad)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(home, "memory"), link); err != nil {
		t.Fatal(err)
	}
	if err := palaceCommandIO(context.Background(), []string{"--home", home, "--out", filepath.Join(link, "view.html")}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Error("--out through a symlink into memory must be refused")
	}
	if head, _ := os.ReadFile(filepath.Join(home, "memory", ".git", "HEAD")); string(head) != "ref: refs/heads/main\n" {
		t.Fatalf("memory HEAD changed: %q", head)
	}
	empty := t.TempDir()
	if err := palaceCommandIO(context.Background(), []string{"--home", empty}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("missing memory must fail")
	}
	if _, err := os.Stat(filepath.Join(empty, "memory")); !os.IsNotExist(err) {
		t.Fatal("palace must not create a memory directory")
	}
}

// gitCommit writes files into the memory worktree and commits them at a fixed
// committer date: one commit for many files, and controllable recency.
func gitCommit(t *testing.T, home, date string, files map[string]string) {
	t.Helper()
	root := filepath.Join(home, "memory")
	for path, content := range files {
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "test"}} {
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

func TestPalaceOrdersByRecencyAndShowsEntriesBeyondListCap(t *testing.T) {
	home, _ := palaceHome(t, nil)
	files := map[string]string{"notes/sub/x.md": "x\n"}
	for i := 0; i <= memory.MaxListEntries; i++ {
		files[fmt.Sprintf("notes/n%02d.md", i)] = fmt.Sprintf("note %d\n", i)
	}
	// notes/ is over the list cap, so its extra children come from the path list.
	gitCommit(t, home, "2021-03-04T12:00:00Z", files)
	gitCommit(t, home, "2022-05-06T12:00:00Z", map[string]string{"notes/n50.md": "newest\n"})
	data, err := os.ReadFile(runPalace(t, "--home", home))
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	for path := range files {
		if strings.Count(page, `title="`+path+`"`) != 1 {
			t.Errorf("%s must appear exactly once", path)
		}
	}
	newest, older := strings.Index(page, `title="notes/n50.md"`), strings.Index(page, `title="notes/n00.md"`)
	if newest > older || !strings.Contains(page, "2022-05-06") || !strings.Contains(page, "2021-03-04") {
		t.Error("entries must be most recently edited first, with dates")
	}
	if strings.Index(page, `title="notes/n00.md"`) > strings.Index(page, `title="notes/sub/"`) {
		t.Error("files must precede subdirectories")
	}
}
