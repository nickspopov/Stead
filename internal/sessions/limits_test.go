package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const testCreator = "cccccccccccccccccccccccccccccccc"

// fill writes a catalog of the given entries; entry i is created and last
// changed at second i.
func fill(t *testing.T, store *testStore, n int, entry func(i int) Session) []Session {
	t.Helper()
	items := make([]Session, n)
	for i := range items {
		items[i] = entry(i)
		items[i].ID = fmt.Sprintf("%032x", i+1)
		items[i].CreatorID = testCreator
		items[i].CreatedAt = time.Unix(int64(i+1), 0).UTC()
		items[i].UpdatedAt = items[i].CreatedAt
	}
	raw, err := json.Marshal(catalog{Schema: 1, Sessions: items})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.PutState(context.Background(), CatalogKey, raw); err != nil {
		t.Fatal(err)
	}
	return items
}

func existing(i int, status string) Session {
	return Session{Name: fmt.Sprintf("name-%d", i), Provider: "fixture", Model: "model-a", CWD: "/work", Status: status}
}

// openedByOlderRelease checks the stored catalog against the rules of releases
// that keep every deleted entry in it: they must open it after a rollback.
func openedByOlderRelease(t *testing.T, store *testStore) catalog {
	t.Helper()
	raw, err := store.GetState(context.Background(), CatalogKey)
	if err != nil {
		t.Fatal(err)
	}
	var c catalog
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&c); err != nil || c.Schema != 1 || len(c.Sessions) > 1000 || len(raw) > 1024*1024 {
		t.Fatalf("schema %d, %d entries, %d bytes, %v", c.Schema, len(c.Sessions), len(raw), err)
	}
	return c
}

func inCatalog(c catalog, id string) bool {
	return slices.ContainsFunc(c.Sessions, func(item Session) bool { return item.ID == id })
}

// stillDeleted checks every answer that a deleted entry gives.
func stillDeleted(t *testing.T, s *Service, id string) {
	t.Helper()
	ctx := context.Background()
	if item, err := s.Get(ctx, id); err != nil || item.ID != id || item.Status != "deleted" || item.CreatorID != testCreator {
		t.Errorf("get %+v %v", item, err)
	}
	if _, err := s.RequireActive(ctx, id); !errors.Is(err, ErrDeleted) {
		t.Errorf("require active: %v", err)
	}
	if _, err := s.Rename(ctx, id, "resurrect"); !errors.Is(err, ErrDeleted) {
		t.Errorf("rename: %v", err)
	}
	if _, err := s.SetSelection(ctx, id, Selection{Provider: "fixture", Model: "model-b"}); !errors.Is(err, ErrDeleted) {
		t.Errorf("selection: %v", err)
	}
	if item, err := s.Delete(ctx, id); err != nil || item.Status != "deleted" {
		t.Errorf("repeated delete %+v %v", item, err)
	}
	if _, err := s.Create(ctx, CreateOptions{ID: id, Name: "resurrect", CWD: t.TempDir()}); err == nil {
		t.Error("the ID of a deleted conversation was created again")
	}
}

func noCleanup(t *testing.T) func(context.Context, string) error {
	return func(_ context.Context, id string) error {
		t.Errorf("cleanup of the deleted %s", id)
		return nil
	}
}

func TestDeletedSessionsGiveRoomForNewOnes(t *testing.T) {
	store := newTestStore(t)
	items := fill(t, store, MaxSessions, func(i int) Session {
		if i == 0 || i >= 5 {
			return existing(i, "active")
		}
		return Session{Status: "deleted"}
	})
	s := service(t, store, noCleanup(t))
	first := create(t, s, "first")
	c := openedByOlderRelease(t, store)
	if inCatalog(c, items[1].ID) || !inCatalog(c, items[2].ID) || !inCatalog(c, items[0].ID) || !inCatalog(c, first.ID) {
		t.Fatal("not the longest deleted entry left the catalog")
	}
	create(t, s, "second")
	openedByOlderRelease(t, store)
	reloaded := service(t, store, noCleanup(t))
	for _, item := range items[1:5] {
		stillDeleted(t, reloaded, item.ID)
	}
	if all, err := reloaded.List(context.Background(), false); err != nil || len(all) != MaxSessions-2 {
		t.Fatalf("%d existing sessions %v", len(all), err)
	}
}

func TestExistingSessionsStillCount(t *testing.T) {
	store := newTestStore(t)
	fill(t, store, MaxSessions, func(i int) Session {
		if i == 7 {
			return existing(i, "deleting") // its history still exists
		}
		return existing(i, "active")
	})
	s := service(t, store, nil)
	if _, err := s.Create(context.Background(), CreateOptions{Name: "one more", CWD: t.TempDir()}); err == nil || err.Error() != "sessions: catalog entry limit reached" {
		t.Fatalf("create at the limit: %v", err)
	}
}

func TestDeletedSessionsGiveRoomInBytes(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	long := "/" + strings.Repeat("d", 2000)
	deleted := func(i int) bool { return i%2 == 1 }
	entry := func(i int) Session {
		if deleted(i) {
			return Session{Status: "deleted"}
		}
		item := existing(i, "active")
		item.CWD = long
		return item
	}
	n, size := 880, MaxCatalogBytes+1
	var items []Session
	for ; size > MaxCatalogBytes; n -= 2 { // as many as fit
		items = fill(t, store, n, entry)
		raw, err := json.Marshal(catalog{Schema: 1, Sessions: items})
		if err != nil {
			t.Fatal(err)
		}
		size = len(raw)
	}
	s := service(t, store, noCleanup(t))
	// A rename to longer names needs room too, not only a create.
	for i := 0; size <= MaxCatalogBytes; i += 2 {
		name := fmt.Sprintf("%d%s", i, strings.Repeat("n", 90))
		item, err := s.Rename(ctx, items[i].ID, name)
		if err != nil || item.ID != items[i].ID || item.Name != name {
			t.Fatalf("rename of %s returned %s %q %v", items[i].ID, item.ID, item.Name, err)
		}
		size += 80
	}
	created, err := s.Create(ctx, CreateOptions{Name: "new", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	c := openedByOlderRelease(t, store)
	if inCatalog(c, items[1].ID) || !inCatalog(c, created.ID) {
		t.Fatal("no deleted entry made room")
	}
	stillDeleted(t, s, items[1].ID)
}

// A write that fails after a deleted entry was copied out changes nothing.
func TestFailedCreateKeepsDeletedSessionsDeleted(t *testing.T) {
	store := newTestStore(t)
	items := fill(t, store, MaxSessions, func(i int) Session {
		if i == 3 {
			return Session{Status: "deleted"}
		}
		return existing(i, "active")
	})
	s := service(t, store, noCleanup(t))
	for _, fail := range []*bool{&store.failWrite, &store.failCreate} {
		*fail = true
		if _, err := s.Create(context.Background(), CreateOptions{Name: "new", CWD: t.TempDir()}); err == nil {
			t.Fatal("injected failure missing")
		}
		*fail = false
		if c := openedByOlderRelease(t, store); len(c.Sessions) != MaxSessions || !inCatalog(c, items[3].ID) {
			t.Fatal("a failed create changed the catalog")
		}
	}
	create(t, s, "new")
	stillDeleted(t, s, items[3].ID)
}
