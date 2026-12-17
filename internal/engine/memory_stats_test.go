package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func TestMemoryStatsPinnedFilesAndExplicitReads(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			var result struct{ Error string }
			if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Text), &result); err != nil || result.Error != "" {
				t.Fatalf("cell: %v %s", err, result.Error)
			}
			return provider.Result{Text: "done"}, nil
		}
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("reads", `import stead
stead.memory.list()
stead.memory.search("DEFERRED-MARKER")
try:
    stead.memory.read("absent.md")
except Exception:
    pass
stead.memory.read("deferred/topic/a.md")
stead.memory.read("deferred/topic/a.md")
assert stead.memory.stats(limit=1)["total"] >= 2`)}}, nil
	}))
	m, root := memoryListEngine(t)
	memoryListCommit(t, root, map[string]string{"facts.md": "# Facts", "deferred/topic/a.md": "DEFERRED-MARKER"}, "2026-01-01T00:00:00Z")
	e.Memory = m.Memory
	if _, err := e.Respond(ctx, id, "test explicit lookups"); err != nil {
		t.Fatal(err)
	}
	stats, err := e.MemoryStats(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.TrackingSince == 0 || len(stats.Days) != 30 || stats.Total != len(stats.Entries) {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	found := false
	for i, n := range stats.Entries {
		if i > 0 && n.Path <= stats.Entries[i-1].Path {
			t.Fatal("not sorted")
		}
		if n.Path == "deferred/topic/a.md" {
			found = true
			if n.AlwaysLoaded || n.Reads != 2 || n.Reads30d != 2 || n.Reads7d != 2 || n.LastRead == 0 || n.LastEdited == 0 {
				t.Fatalf("bad deferred stats: %+v", n)
			}
		} else if !n.AlwaysLoaded || n.Reads != 0 {
			t.Fatalf("unexpected root: %+v", n)
		}
	}
	if !found {
		t.Fatal("missing note")
	}
	if err := e.Memory.Delete(ctx, "deferred/topic/a.md", "remove test note"); err != nil {
		t.Fatal(err)
	}
	current, err := e.MemoryStats(ctx, "")
	if err != nil || current.Total != stats.Total-1 {
		t.Fatalf("deleted note: %+v %v", current, err)
	}
	ctx = context.WithValue(ctx, memoryPinKey{}, &memoryPin{view: memory.Pinned(stats.Revision)})
	raw, err := e.capability(ctx, id, "memory.stats", json.RawMessage(`{"offset":1,"limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var page store.MemoryStats
	if err = json.Unmarshal(raw, &page); err != nil || len(page.Entries) != 1 || page.Entries[0] != stats.Entries[1] || page.Total != stats.Total || page.Revision != stats.Revision {
		t.Fatalf("bad page: %+v %v", page, err)
	}
	for _, args := range []string{`{"offset":-1}`, `{"limit":0}`, `{"limit":101}`, `{"path":"x"}`} {
		if _, err = e.capability(ctx, id, "memory.stats", json.RawMessage(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
}
