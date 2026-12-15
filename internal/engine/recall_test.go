package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// recall.search through the Python bridge: the default list is unchanged,
// page, source, range and casefold reach the store, and recall.read returns
// the neighbours of a hit.
func TestRecallSearchPagesThroughPython(t *testing.T) {
	ctx := context.Background()
	var results []string
	var code string
	e, id := reviewEngine(t, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		if last := r.Messages[len(r.Messages)-1]; last.Role == "tool" {
			results = append(results, last.Text)
			return provider.Result{Text: "done"}, nil
		}
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("recall", code)}}, nil
	}))
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	appendRow := func(conv string, m store.Message) int64 {
		t.Helper()
		if err := e.Store.Append(ctx, conv, m); err != nil {
			t.Fatal(err)
		}
		rows, err := e.Store.Messages(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		return rows[len(rows)-1].ID
	}
	decision := appendRow(id, store.Message{Role: "user", Text: "Use the Ma\u00dfstab 1:50", Source: store.Source{Kind: "owner", Via: "local", RequestID: "request-1"}})
	appendRow(id, store.Message{Role: "user", Text: "legacy Ma\u00dfstab row"})
	appendRow(id, store.Message{Role: "user", Text: "unchecked Ma\u00dfstab", Source: store.Source{Kind: "owner", Via: "slack"}})
	appendRow(id, store.Message{Role: "user", Text: "attached Ma\u00dfstab", Source: store.Source{Kind: "owner", Via: "slack", Relation: "owner", Event: "attachment-update"}})
	var last int64
	for i := 0; i < 55; i++ {
		last = appendRow(id, store.Message{Role: "assistant", Text: fmt.Sprintf("Ma\u00dfstab copy %d", i), Source: store.Source{Kind: "assistant"}})
		appendRow(other, store.Message{Role: "user", Text: "Ma\u00dfstab elsewhere", Source: store.Source{Kind: "owner", Via: "local"}})
	}
	code = fmt.Sprintf(`import stead
last, decision = %d, %d
plain = stead.recall.search("Ma\u00dfstab", scope="here", limit=50)
assert isinstance(plain, list) and len(plain) == 50 and all("source" not in h for h in plain), plain[:1]
assert stead.recall.search("MASSSTAB", scope="here", through=last) == []
owner = stead.recall.search("MASSSTAB", scope="here", casefold=True, page=True, source={"kind": "owner"}, through=last)
assert owner == {"hits": owner["hits"]} and len(owner["hits"]) == 1, owner
hit = owner["hits"][0]
assert hit["message_id"] == decision and hit["source"] == {"kind": "owner", "via": "local"} and "Ma\u00dfstab" in hit["snippet"], hit
seen, through = [], last
while True:
    page = stead.recall.search("massstab", scope="here", casefold=True, page=True, through=through, limit=50)
    seen += [h["message_id"] for h in page["hits"]]
    assert all(h.get("source", {}).get("kind") in (None, "owner", "assistant") for h in page["hits"])
    if "next_through" not in page:
        break
    through = page["next_through"]
assert len(seen) == 59 == len(set(seen)) and seen == sorted(seen, reverse=True), seen
attached = stead.recall.search("attached", scope="here", page=True, through=last)["hits"]
assert attached[0]["source"] == {"kind": "owner", "via": "slack", "relation": "owner", "event": "attachment-update"}, attached
legacy = stead.recall.search("legacy", scope="here", page=True, through=last)["hits"]
assert len(legacy) == 1 and "source" not in legacy[0], legacy
ranged = stead.recall.search("Ma\u00dfstab", page=True, from_id=decision, through=decision + 5, limit=50)
assert len(ranged["hits"]) == 6 and any(not h["here"] for h in ranged["hits"]), ranged
for bad, message in (({"author": "owner"}, "unknown source key"), ({"kind": ""}, "non-empty"), ({"kind": None}, "non-empty"), ({}, "at least one"), (None, "at least one"), ("owner", "at least one")):
    try:
        stead.recall.search("x", page=True, source=bad)
    except Exception as error:
        assert message in str(error), (bad, error)
    else:
        raise AssertionError(("source accepted", bad))
for paged in (False, True):
    try:
        stead.recall.search("x", page=paged, from_id=8, through=2)
    except Exception as error:
        assert "recall range" in str(error), error
    else:
        raise AssertionError("invalid search range accepted")
around = stead.recall.read(decision, before=2, after=2)
assert [m["id"] for m in around["messages"]][0] == decision and len(around["messages"]) == 3, around
assert around["messages"][0]["source"]["kind"] == "owner"
print("RECALL-OK")`, last, decision)
	if _, err = e.Respond(ctx, id, "look it up"); err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !strings.Contains(results[0], "RECALL-OK") {
		t.Fatalf("cell result %q", results)
	}
}

// A memory none child keeps searching only its own conversation with the
// new arguments, and cannot read a neighbour across conversations.
func TestRecallSearchMemoryNoneStaysHere(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"brief","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, conv := range []string{parent, none.ID, parent} {
		if err = e.Store.Append(ctx, conv, store.Message{Role: "user", Text: "shared marker", Source: store.Source{Kind: "owner"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = e.capability(ctx, none.ID, "recall.search", json.RawMessage(`{"query":"shared marker","page":true,"source":{"kind":"owner"}}`)); err == nil || !strings.Contains(err.Error(), "memory none") {
		t.Fatalf("scope all from none child: %v", err)
	}
	raw, err := e.capability(ctx, none.ID, "recall.search", json.RawMessage(`{"query":"SHARED MARKER","scope":"here","page":true,"casefold":true,"source":{"kind":"owner"},"from_id":1,"through":1000000}`))
	if err != nil {
		t.Fatal(err)
	}
	var page store.RecallHitPage
	if err = json.Unmarshal(raw, &page); err != nil || len(page.Hits) != 1 || page.Hits[0].ConversationID != none.ID {
		t.Fatalf("none child hits %s %v", raw, err)
	}
	if _, err = e.capability(ctx, none.ID, "recall.read", json.RawMessage(fmt.Sprintf(`{"message_id":%d,"before":5,"after":5}`, page.Hits[0].MessageID-1))); err == nil || !strings.Contains(err.Error(), "memory none") {
		t.Fatalf("neighbour in parent from none child: %v", err)
	}
}
