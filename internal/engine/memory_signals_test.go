package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
)

func TestMemorySignalsRecordMetadataOnly(t *testing.T) {
	ctx := context.Background()
	e, id := reviewEngine(t, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Messages[len(r.Messages)-1].Role == "tool" {
			return provider.Result{Text: "done"}, nil
		}
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("signals", `import stead
stead.call("memory.search", query="needle-term")
assert stead.memory.search("absent-term") == []
try:
    stead.call("memory.read", path="private/missing.md")
except Exception:
    pass
stead.call("memory.list")
stead.call("recall.search", query="needle-term", scope="here")
stead.call("recall.search", query="needle-term", scope="here", page=True, limit=1)
found = stead.memory.search("needle-term LIVES notes/fact")
if found != [{"Path": "notes/fact.md", "Terms": ["needle-term", "LIVES", "notes/fact"], "Lines": [{"Line": 1, "Text": "needle-term lives here"}]}]:
    raise AssertionError(found)
if [match["Path"] for match in stead.memory.search("oversize/ needle-term")] != ["notes/fact.md", "oversize/a.md", "oversize/b.md"]:
    raise AssertionError("three files expected")
try:
    stead.call("memory.search", query="needle-term", next="cursor")
except Exception:
    pass
else:
    raise AssertionError("next accepted")
try:
    stead.memory.search(" ")
except Exception:
    pass
else:
    raise AssertionError("blank query accepted")
stead.call("runtime.info")`)}}, nil
	}))
	root := filepath.Join(t.TempDir(), "memory")
	m, err := memory.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	memoryListCommit(t, root, map[string]string{
		"notes/fact.md": "needle-term lives here\n",
		"oversize/a.md": strings.Repeat("<", 20000),
		"oversize/b.md": strings.Repeat("<", 20000),
	}, "2026-01-01T00:00:00Z")
	e.Memory = m
	if _, err = e.Respond(ctx, id, "look up needle-term"); err != nil {
		t.Fatal(err)
	}
	runs, err := e.Store.RecentRuns(ctx, id, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %+v %v", runs, err)
	}
	all, err := e.Store.RunEvents(ctx, runs[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	var signals []string
	var cellStarted, toolNS int64
	for _, event := range all {
		switch {
		case event.Kind == "tool":
			cellStarted, toolNS = event.StartedNS, event.FinishedNS-event.StartedNS
		case event.Kind == "host" && (strings.HasPrefix(event.Detail, "memory.") || strings.HasPrefix(event.Detail, "recall.")):
			if event.Status != "ok" || event.FinishedNS != event.StartedNS {
				t.Fatalf("signal not zero-duration ok: %+v", event)
			}
			signals = append(signals, event.Detail)
		}
	}
	for _, event := range all {
		if event.Kind == "host" && (strings.HasPrefix(event.Detail, "memory.") || strings.HasPrefix(event.Detail, "recall.")) && event.StartedNS != cellStarted {
			t.Fatalf("signal not stamped at cell start %d: %+v", cellStarted, event)
		}
	}
	want := []string{"memory.search ok matches=1", "memory.search ok empty", "memory.read error", "memory.list ok", "recall.search ok", "recall.search ok matches=1", "memory.search ok matches=1", "memory.search ok matches=3", "memory.search error", "memory.search error"}
	if len(signals) != len(want) {
		t.Fatalf("signals %q", signals)
	}
	for i, detail := range signals {
		if i == 4 {
			if !strings.HasPrefix(detail, "recall.search ok matches=") {
				t.Fatalf("recall signal %q", detail)
			}
			continue
		}
		if detail != want[i] {
			t.Fatalf("signal %d = %q, want %q", i, detail, want[i])
		}
	}
	for _, leak := range []string{"needle", "absent", "private", "missing", "notes/"} {
		for _, detail := range signals {
			if strings.Contains(detail, leak) {
				t.Fatalf("signal %q leaks %q", detail, leak)
			}
		}
	}
	if runs[0].ToolCalls != 1 || runs[0].Failed != 0 || runs[0].ToolNS != toolNS {
		t.Fatalf("signals changed run totals: %+v (tool %d ns)", runs[0], toolNS)
	}
	if _, err = e.capability(ctx, id, "memory.search", json.RawMessage(`{"query":"needle-term"}`)); err != nil {
		t.Fatal(err)
	}
	after, err := e.Store.RunEvents(ctx, runs[0].RunID)
	if err != nil || len(after) != len(all) {
		t.Fatalf("call outside a run recorded a signal: %d -> %d %v", len(all), len(after), err)
	}
}
