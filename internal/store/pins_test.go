package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestPinsMergeAndKeepOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	name := map[string]string{}
	var ids []string
	for _, n := range []string{"a", "b", "c", "d"} {
		id, err := s.CreateConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		name[id], ids = n, append(ids, id)
	}
	a, b, c, d := ids[0], ids[1], ids[2], ids[3]
	want := func(what, want string) {
		t.Helper()
		views, err := s.ConversationViews(ctx)
		if err != nil {
			t.Fatal(err)
		}
		views = slices.DeleteFunc(views, func(v ConversationView) bool { return v.PinOrder == 0 })
		slices.SortFunc(views, func(x, y ConversationView) int { return int(x.PinOrder - y.PinOrder) })
		got := ""
		for _, v := range views {
			got += name[v.ID]
			if one, err := s.ConversationView(ctx, v.ID); err != nil || one.PinOrder != v.PinOrder {
				t.Fatal(one, err)
			}
		}
		if got != want {
			t.Fatalf("%s: pinned %q, want %q", what, got, want)
		}
	}
	set := func(id string, pinned, changed bool) {
		t.Helper()
		if got, err := s.SetConversationPinned(ctx, id, pinned, nil); err != nil || got != changed {
			t.Fatalf("set %s %v: changed %v, %v", name[id], pinned, got, err)
		}
	}
	load := func(changed bool, ids ...string) {
		t.Helper()
		if got, err := s.ImportPins(ctx, ids); err != nil || got != changed {
			t.Fatalf("import: changed %v, %v", got, err)
		}
	}
	load(true, b, a, b, "gone")
	want("the Mac's pins", "ba")
	set(b, false, true)
	set(a, true, false)
	load(false, b, a)
	want("a repeated import", "a")
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	load(true, c, b, a)
	want("the phone's pins, months later", "ac")
	set(b, true, true)
	want("pinned again, last", "acb")
	if _, err = s.SetConversationPinned(ctx, d, true, map[string]json.RawMessage{"receipt": json.RawMessage("{")}); err == nil {
		t.Fatal("pinned without a receipt")
	}
	want("a pin without its receipt", "acb")
	set(d, false, true)
	load(false, d)
	want("one unpinned before any import", "acb")
	if _, err = s.SetConversationPinned(ctx, "missing", true, nil); err == nil {
		t.Fatal("pinned a conversation that does not exist")
	}
}
