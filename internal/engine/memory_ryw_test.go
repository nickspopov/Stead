package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
)

// Reads, listings and searches in the same model step see the step's
// own committed writes and deletes.
func TestMemoryReadYourWritesSameCell(t *testing.T) {
	e, id := reviewEngine(t, nil)
	memoryTestSetup(t, e)
	if err := e.Memory.Write(context.Background(), "projects/old.md", "# Old\n\nold-token\n", "seed"); err != nil {
		t.Fatal(err)
	}
	output, _ := memoryTestCell(t, e, id, `import stead
stead.call("memory.read", path="projects/old.md")
stead.call("memory.write", path="projects/old.md", content="# Old\n\nnew-token\n")
stead.call("memory.write", path="projects/new.md", content="# New\n")
got = stead.call("memory.read", path="projects/old.md")
assert got == "# Old\n\nnew-token\n", ("stale read", got)
assert stead.call("memory.read", path="projects/new.md") == "# New\n"
listing = stead.call("memory.list", dir="projects")
assert {e["Path"] for e in listing["Entries"]} == {"projects/new.md", "projects/old.md"}, listing
assert [m["Path"] for m in stead.call("memory.search", query="new-token")] == ["projects/old.md"]
assert stead.call("memory.search", query="old-token") == []
stead.call("memory.delete", path="projects/new.md")
try:
    stead.call("memory.read", path="projects/new.md")
    raise AssertionError("deleted file still readable")
except Exception as error:
    assert "not exist" in str(error), error
print("ryw ok")`)
	if !strings.Contains(output.Stdout, "ryw ok") {
		t.Fatalf("output: %+v", output)
	}
}

// Concurrent host calls from one cell: all writes are visible to reads that
// start after the writes returned.
func TestMemoryReadYourWritesConcurrentCalls(t *testing.T) {
	e, id := reviewEngine(t, nil)
	memoryTestSetup(t, e)
	output, _ := memoryTestCell(t, e, id, `import asyncio, stead
paths = [f"notes/n{i}.md" for i in range(8)]
await asyncio.gather(*(stead.acall("memory.write", path=p, content=f"# {p}\n") for p in paths),
                     *(stead.acall("memory.list", dir="") for _ in range(4)))
reads = await asyncio.gather(*(stead.acall("memory.read", path=p) for p in paths))
assert reads == [f"# {p}\n" for p in paths], reads
assert (await stead.acall("memory.list", dir="notes"))["Total"] == 8
print("concurrent ok")`)
	if !strings.Contains(output.Stdout, "concurrent ok") {
		t.Fatalf("output: %+v", output)
	}
}

// A commit by another writer after the step was built stays invisible, also
// after the step's own write: the view is the pin plus own files only.
func TestMemoryPinIsolationAfterOwnWrite(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	calls := 0
	var output kernel.Result
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			if err := e.Memory.Write(ctx, "projects/foreign.md", "# Foreign\n", "other writer"); err != nil {
				t.Fatal(err)
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("isolation", `import stead
try:
    stead.call("memory.read", path="projects/foreign.md")
    raise AssertionError("foreign commit visible before own write")
except Exception as error:
    assert "not exist" in str(error), error
stead.call("memory.write", path="projects/own.md", content="# Own\n")
assert stead.call("memory.read", path="projects/own.md") == "# Own\n"
try:
    stead.call("memory.read", path="projects/foreign.md")
    raise AssertionError("foreign commit visible after own write")
except Exception as error:
    assert "not exist" in str(error), error
assert [e["Path"] for e in stead.call("memory.list", dir="projects")["Entries"]] == ["projects/own.md"]
assert stead.call("memory.search", query="Foreign") == []
print("isolation ok")`)}}, nil
		}
		if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil {
			t.Fatal(err)
		}
		return provider.Result{Text: "done"}, nil
	})
	var id string
	e, id = reviewEngine(t, p)
	memoryTestSetup(t, e)
	if _, err := e.Respond(ctx, id, "isolation"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.Stdout, "isolation ok") {
		t.Fatalf("output: %+v", output)
	}
}

// A write in one conversation's step does not move another step's pin.
func TestMemoryPinIsPerStep(t *testing.T) {
	e, _ := reviewEngine(t, nil)
	memoryTestSetup(t, e)
	ctx := context.Background()
	if err := e.Memory.Write(ctx, "projects/a.md", "# A1\n", "seed"); err != nil {
		t.Fatal(err)
	}
	base, err := e.Memory.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writerPin := &memoryPin{view: memory.Pinned(base.Revision)}
	writer := context.WithValue(ctx, memoryPinKey{}, writerPin)
	reader := context.WithValue(ctx, memoryPinKey{}, &memoryPin{view: memory.Pinned(base.Revision)})
	if _, err = e.capability(writer, "owner", "memory.read", json.RawMessage(`{"path":"projects/a.md"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := e.capability(writer, "owner", "memory.write", json.RawMessage(`{"path":"projects/a.md","content":"# A2\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	var written struct{ Revision string }
	if err = json.Unmarshal(raw, &written); err != nil || writerPin.get().LastCommit() != written.Revision || writerPin.get().Revision() != base.Revision {
		t.Fatalf("writer view: %+v after %s (%v)", writerPin.get(), raw, err)
	}
	for name, c := range map[string]context.Context{"writer": writer, "reader": reader} {
		raw, err := e.capability(c, "owner", "memory.read", json.RawMessage(`{"path":"projects/a.md"}`))
		if err != nil {
			t.Fatal(err)
		}
		var got string
		_ = json.Unmarshal(raw, &got)
		if want := map[string]string{"writer": "# A2\n", "reader": "# A1\n"}[name]; got != want {
			t.Errorf("%s read %q, want %q", name, got, want)
		}
	}
}
