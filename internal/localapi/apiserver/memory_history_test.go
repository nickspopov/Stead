package apiserver

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryHistoryAndVersion(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	for _, text := range []string{"# Deploy\n\nOne.\n", "# Deploy\n\nOne.\nTwo.\n", "# Deploy\n\nThree.\n"} {
		if err := d.host.Memory.Write(ctx, "notes/deploy.md", text, "Edit deploy note"); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := d.client.MemoryTree(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.client.MemoryHistory(ctx, tree.Revision, "notes/deploy.md", "", 2)
	if err != nil || first.Revision != tree.Revision || len(first.Versions) != 2 || first.NextCursor != "2" || first.Versions[0].Commit != tree.Revision {
		t.Fatalf("first page %+v err=%v", first, err)
	}
	v := first.Versions[0]
	if v.Change != "modified" || v.Author != "Stead" || v.Message != "Edit deploy note" || v.Time == 0 || v.Parent == "" {
		t.Fatalf("version %+v", v)
	}
	rest, err := d.client.MemoryHistory(ctx, tree.Revision, "notes/deploy.md", first.NextCursor, 2)
	if err != nil || len(rest.Versions) != 1 || rest.NextCursor != "" || rest.Versions[0].Change != "added" {
		t.Fatalf("second page %+v err=%v", rest, err)
	}
	pair, err := d.client.MemoryVersion(ctx, tree.Revision, v.Commit, "notes/deploy.md")
	if err != nil || pair.Current.Content == nil || pair.Current.Content.Text != "# Deploy\n\nThree.\n" || pair.Previous == nil ||
		pair.Previous.Commit != v.Parent || pair.Previous.Content == nil || pair.Previous.Content.Text != "# Deploy\n\nOne.\nTwo.\n" {
		t.Fatalf("pair %+v err=%v", pair, err)
	}
	added, err := d.client.MemoryVersion(ctx, tree.Revision, rest.Versions[0].Commit, "notes/deploy.md")
	if err != nil || added.Previous == nil || added.Previous.Content != nil {
		t.Fatalf("added pair %+v err=%v", added, err)
	}
	status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/memory/history?"+url.Values{"revision": {tree.Revision}, "path": {"notes/deploy.md"}}.Encode(), "")
	if status != http.StatusOK || strings.Contains(string(body), "@") || strings.Contains(string(body), "email") {
		t.Fatalf("history body %d %s", status, body)
	}
	zero := strings.Repeat("0", 40)
	q := func(pairs ...string) string {
		v := url.Values{}
		for i := 0; i+1 < len(pairs); i += 2 {
			v.Set(pairs[i], pairs[i+1])
		}
		return v.Encode()
	}
	for path, want := range map[string]int{
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "notes/deploy.md", "cursor", "x"):    http.StatusBadRequest,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "notes/deploy.md", "cursor", "0"):    http.StatusBadRequest,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "notes/deploy.md", "cursor", "-1"):   http.StatusBadRequest,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "notes/deploy.md", "limit", "101"):   http.StatusBadRequest,
		"/v1/profiles/default/memory/history?" + q("revision", "HEAD", "path", "notes/deploy.md"):                          http.StatusBadRequest,
		"/v1/profiles/default/memory/history?" + q("revision", zero, "path", "notes/deploy.md"):                            http.StatusNotFound,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "../state.sqlite"):                   http.StatusNotFound,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", ".git/config"):                       http.StatusNotFound,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision, "path", "missing.md"):                        http.StatusNotFound,
		"/v1/profiles/default/memory/history?" + q("revision", tree.Revision):                                              http.StatusNotFound,
		"/v1/profiles/other/memory/history?" + q("revision", tree.Revision, "path", "notes/deploy.md"):                     http.StatusNotFound,
		"/v1/profiles/default/memory/version?" + q("revision", tree.Revision, "path", "notes/deploy.md"):                   http.StatusBadRequest,
		"/v1/profiles/default/memory/version?" + q("revision", tree.Revision, "commit", "HEAD", "path", "notes/deploy.md"): http.StatusBadRequest,
		"/v1/profiles/default/memory/version?" + q("revision", tree.Revision, "commit", zero, "path", "notes/deploy.md"):   http.StatusNotFound,
		"/v1/profiles/default/memory/version?" + q("revision", tree.Revision, "commit", v.Commit, "path", "missing.md"):    http.StatusNotFound,
		"/v1/profiles/default/memory/version?" + q("revision", zero, "commit", v.Commit, "path", "notes/deploy.md"):        http.StatusNotFound,
	} {
		if status, body := raw(t, d, http.MethodGet, path, ""); status != want {
			t.Errorf("%s status %d, want %d: %s", path, status, want, body)
		}
	}
	// The first page pinned at tree.Revision stays the same after a newer commit.
	if err := d.host.Memory.Write(ctx, "notes/deploy.md", "# Deploy\n\nFour.\n", "Edit again"); err != nil {
		t.Fatal(err)
	}
	again, err := d.client.MemoryHistory(ctx, tree.Revision, "notes/deploy.md", "", 2)
	if err != nil || again.Versions[0].Commit != first.Versions[0].Commit {
		t.Fatalf("pinned page moved %+v err=%v", again, err)
	}
}

// gitIn runs plumbing in the daemon's memory repository as an external writer
// would, without hooks or user configuration.
func gitIn(t *testing.T, dir string, input string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=External", "-c", "user.email=external@example.com", "-C", dir}, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestMemoryHistoryRefusesNonRegularFiles(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if err := d.host.Memory.Write(ctx, "notes/deploy.md", "# Deploy\n", "Add deploy note"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d.home, "memory")
	commit := func(mode, content, message string) string {
		base := gitIn(t, dir, "", nil, "rev-parse", "refs/heads/main")
		blob := gitIn(t, dir, content, nil, "hash-object", "-w", "--stdin")
		index := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
		gitIn(t, dir, "", index, "read-tree", base)
		gitIn(t, dir, "", index, "update-index", "--cacheinfo", mode, blob, "notes/deploy.md")
		tree := gitIn(t, dir, "", index, "write-tree")
		c := gitIn(t, dir, message+"\n", nil, "commit-tree", tree, "-p", base)
		gitIn(t, dir, "", nil, "update-ref", "refs/heads/main", c, base)
		return c
	}
	executable := commit("100755", "# Deploy\nrun me\n", "executable")
	symlink := commit("120000", "../../state.sqlite", "symlink")
	repaired := commit("100644", "# Deploy\nfixed\n", "repair")
	q := func(pairs ...string) string {
		v := url.Values{}
		for i := 0; i+1 < len(pairs); i += 2 {
			v.Set(pairs[i], pairs[i+1])
		}
		return v.Encode()
	}
	history, err := d.client.MemoryHistory(ctx, repaired, "notes/deploy.md", "", 10)
	if err != nil || len(history.Versions) != 4 {
		t.Fatalf("repaired history %+v err=%v", history, err)
	}
	for path, want := range map[string]int{
		// File state: a pin whose file is an executable or a symlink.
		"/v1/profiles/default/memory/history?" + q("revision", executable, "path", "notes/deploy.md"): http.StatusNotFound,
		"/v1/profiles/default/memory/history?" + q("revision", symlink, "path", "notes/deploy.md"):    http.StatusNotFound,
		// Version access: either side an executable or a symlink.
		"/v1/profiles/default/memory/version?" + q("revision", repaired, "commit", executable, "path", "notes/deploy.md"): http.StatusNotFound,
		"/v1/profiles/default/memory/version?" + q("revision", repaired, "commit", symlink, "path", "notes/deploy.md"):    http.StatusNotFound,
		"/v1/profiles/default/memory/version?" + q("revision", repaired, "commit", repaired, "path", "notes/deploy.md"):   http.StatusNotFound,
		// A regular version with an absent previous side still reads.
		"/v1/profiles/default/memory/version?" + q("revision", repaired, "commit", history.Versions[3].Commit, "path", "notes/deploy.md"): http.StatusOK,
	} {
		if status, body := raw(t, d, http.MethodGet, path, ""); status != want || strings.Contains(string(body), "state.sqlite") {
			t.Errorf("%s status %d, want %d: %s", path, status, want, body)
		}
	}
}
