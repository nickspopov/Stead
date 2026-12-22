package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
)

func memoryListEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "memory")
	m, err := memory.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &Engine{Memory: m}, root
}

// All files and Git operations are synthetic and confined to this test's home.
func memoryListCommit(t *testing.T, root string, files map[string]string, date string) {
	t.Helper()
	for path, content := range files {
		path = filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "--", "."}, {"commit", "-m", "synthetic listing fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false", "-c", "user.name=Stead", "-c", "user.email=stead@localhost"}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git %v: %s: %v", args, out, err)
		}
	}
}

func memoryListCall(t *testing.T, e *Engine, ctx context.Context, args string) memory.Listing {
	t.Helper()
	raw, err := e.capability(ctx, "owner", "memory.list", json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	var listing memory.Listing
	if err = json.Unmarshal(raw, &listing); err != nil {
		t.Fatal(err)
	}
	return listing
}

func TestMemoryListCapabilityBrowseAndDiscover(t *testing.T) {
	e, root := memoryListEngine(t)
	ctx := context.Background()
	memoryListCommit(t, root, map[string]string{
		"projects/MEMORY.md":       "# Projects\nPublic project index.\n",
		"projects/alpha.md":        "---\ndescription: Alpha development\n---\n# Stead\n",
		"projects/other/MEMORY.md": "# Another project\n",
		"projects/other/deep.md":   "# Deep deferred file\n",
	}, "2030-01-01T00:00:00Z")
	snapshot, err := e.Memory.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rootListing := memoryListCall(t, e, ctx, `{}`)
	if rootListing.Revision != snapshot.Revision || rootListing.Dir != "" || rootListing.Index == "" || rootListing.Total != 4 {
		t.Fatalf("root listing: %+v", rootListing)
	}
	if explicit := memoryListCall(t, e, ctx, `{"dir":""}`); !reflect.DeepEqual(explicit, rootListing) {
		t.Fatal("omitted and empty root differ")
	}
	listing := memoryListCall(t, e, ctx, `{"dir":"projects"}`)
	if listing.Dir != "projects" || listing.Index != "# Projects\nPublic project index.\n" || listing.Total != 2 || len(listing.Entries) != 2 {
		t.Fatalf("project listing: %+v", listing)
	}
	if got := listing.Entries[0]; got.Path != "projects/alpha.md" || got.Directory || got.Description != "Alpha development" || got.LastEdited == 0 {
		t.Fatalf("file listing: %+v", got)
	}
	if got := listing.Entries[1]; got.Path != "projects/other/" || !got.Directory || got.Description != "Another project" {
		t.Fatalf("directory listing: %+v", got)
	}
	for _, method := range []string{"capabilities.describe", "capabilities.search"} {
		raw, err := e.capability(ctx, "owner", method, json.RawMessage(`{"method":"memory.list","query":"memory.list"}`))
		if err != nil {
			t.Fatal(err)
		}
		var items []Capability
		if method == "capabilities.describe" {
			var item Capability
			if err = json.Unmarshal(raw, &item); err != nil {
				t.Fatal(err)
			}
			items = append(items, item)
		} else if err = json.Unmarshal(raw, &items); err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || items[0].Name != "memory.list" || len(items[0].Arguments) != 1 || items[0].Arguments["dir"] == "" {
			t.Fatalf("undiscoverable or wrong arguments: %s", raw)
		}
	}
}

func TestMemoryListCapabilityRejectsInvalidArguments(t *testing.T) {
	e, _ := memoryListEngine(t)
	ctx := context.Background()
	for _, args := range []string{`null`, `[]`, `"notes"`, ``, `{`, `{} {}`, `{"dir":1}`, `{"dir":false}`, `{"dir":null}`, `{"path":"notes"}`, `{"Dir":"notes"}`, `{"dir":"","revision":"main"}`, `{"session_id":"foreign"}`, `{"global":true}`} {
		if _, err := e.capability(ctx, "owner", "memory.list", json.RawMessage(args)); err == nil {
			t.Errorf("accepted invalid arguments %q", args)
		}
	}
	for _, dir := range []string{"../x", "/absolute", "notes/", "notes//x", ".git", "notes/.hidden", `notes\x`, "notes/../x", "notes\nx"} {
		args, _ := json.Marshal(map[string]string{"dir": dir})
		if _, err := e.capability(ctx, "owner", "memory.list", args); err == nil {
			t.Errorf("accepted invalid directory %q", dir)
		}
	}
	if _, err := e.capability(ctx, "owner", "memory.list", json.RawMessage(`{"dir":"missing"}`)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory: %v", err)
	}
	badRevision := context.WithValue(ctx, memoryPinKey{}, &memoryPin{view: memory.Pinned("not-a-commit")})
	if _, err := e.capability(badRevision, "owner", "memory.list", json.RawMessage(`{}`)); err == nil {
		t.Fatal("invalid request revision silently fell back to current main")
	}
	if _, err := (&Engine{}).capability(ctx, "owner", "memory.list", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("missing memory: %v", err)
	}
}

func TestMemoryListRequestPinning(t *testing.T) {
	e, id := reviewEngine(t, nil)
	memoryTestSetup(t, e)
	if err := e.Memory.Write(context.Background(), "projects/old.md", "# Old\n", "seed navigation"); err != nil {
		t.Fatal(err)
	}
	_, requests := memoryTestCell(t, e, id, `import stead
old = stead.call("memory.list", dir="projects")
written = stead.call("memory.write", path="projects/new.md", content="# New\n")
assert set(written) == {"revision", "path", "characters"} and written["path"] == "projects/new.md" and len(written["revision"]) >= 40, written
own = stead.call("memory.list", dir="projects")
assert own["Revision"] == old["Revision"], (old, own)
assert [entry["Path"] for entry in own["Entries"]] == ["projects/new.md", "projects/old.md"], own
print("list sees own committed write")`)
	if len(requests) != 2 || !strings.Contains(requests[1].System, "- projects/\n  - new.md — New\n  - old.md — Old\n") {
		t.Fatal("next inference did not advance to committed write")
	}
	memoryTestCell(t, e, id, `import stead
latest = stead.call("memory.list", dir="projects")
assert latest["Total"] == 2
assert {entry["Path"] for entry in latest["Entries"]} == {"projects/new.md", "projects/old.md"}
print("next request advanced")`)
}

func memoryTestSetup(t *testing.T, e *Engine) {
	t.Helper()
	m, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Memory = m
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
}

func memoryTestCell(t *testing.T, e *Engine, id, code string) (kernel.Result, []provider.Request) {
	t.Helper()
	var requests []provider.Request
	var output kernel.Result
	e.Provider = reviewProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
		requests = append(requests, request)
		if len(requests) == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("memory-cell", code)}}, nil
		}
		if len(requests) != 2 {
			t.Fatal("unexpected extra inference")
		}
		last := request.Messages[len(request.Messages)-1]
		if last.Role != "tool" || last.ToolName != "python_repl" {
			t.Fatalf("not a Python result: %+v", last)
		}
		if err := json.Unmarshal([]byte(last.Text), &output); err != nil {
			t.Fatal(err)
		}
		return provider.Result{Text: "done"}, nil
	})
	if _, err := e.Respond(context.Background(), id, "exercise committed memory"); err != nil {
		t.Fatal(err)
	}
	if output.Error != "" {
		t.Fatalf("Python cell failed: %s\n%s", output.Error, output.Stdout)
	}
	return output, requests
}
