package host_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/store"
)

func TestPinConversation(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	if err := f.h.Store.ImportArchive(ctx, []store.ArchiveConversation{{ID: "old", Messages: []store.Message{{Role: "user", Text: "archived", CreatedNS: 1}}}}); err != nil {
		t.Fatal(err)
	}
	archives, err := f.h.Store.ArchiveViews(ctx, 0, 1)
	if err != nil || len(archives) != 1 {
		t.Fatal(archives, err)
	}
	mac, phone, slack := f.create(t, "c1", "mac"), f.create(t, "c2", "phone"), f.create(t, "c3", "slack")
	f.slackRoute(t, slack)
	child, err := f.h.Tasks.Spawn(ctx, mac, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	resident, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hub := engine.NewHub()
	f.e.Observer = hub
	order := func(id string) int64 {
		t.Helper()
		v, err := f.h.Store.ConversationView(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return v.PinOrder
	}
	// Two devices pin different conversations at the same time.
	var both sync.WaitGroup
	for _, id := range []string{mac, phone} {
		both.Go(func() {
			if _, err := f.h.PinConversation(ctx, host.PinRequest{RequestID: "pin-" + id, ConversationID: id, Pinned: true}); err != nil {
				t.Error(err)
			}
		})
	}
	both.Wait()
	if order(mac) == 0 || order(phone) == 0 || order(mac) == order(phone) {
		t.Fatalf("pins %d, %d", order(mac), order(phone))
	}
	if _, err = f.h.PinConversation(ctx, host.PinRequest{RequestID: "unpin", ConversationID: mac}); err != nil {
		t.Fatal(err)
	}
	// A repeated old request does not run again.
	if r, err := f.h.PinConversation(ctx, host.PinRequest{RequestID: "pin-" + mac, ConversationID: mac, Pinned: true}); err != nil || !r.Duplicate || order(mac) != 0 {
		t.Fatal(r, err, order(mac))
	}
	for id, want := range map[string]error{child.ID: host.ErrUnsupported, archives[0].ID: host.ErrUnsupported, resident: host.ErrUnsupported, "missing": host.ErrNotFound} {
		if _, err := f.h.PinConversation(ctx, host.PinRequest{RequestID: "refuse-" + id, ConversationID: id, Pinned: true}); !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", id, err, want)
		}
	}
	events, _ := hub.Subscribe(0, 1024)
	local := []string{"missing", mac, child.ID, archives[0].ID, resident, slack, phone}
	for range 2 {
		if err = f.h.ImportPins(ctx, local); err != nil {
			t.Fatal(err)
		}
	}
	events.Close()
	announced := 0 // the import names no conversation; the child task has events of its own
	for e := range events.Events() {
		if e.Kind == engine.EventSnapshotInvalidate && e.ConversationID == "" {
			announced++
		}
	}
	if order(mac) != 0 || order(slack) <= order(phone) || order(child.ID) != 0 || order(resident) != 0 || announced != 1 {
		t.Fatalf("after the import: %d %d %d, %d events", order(mac), order(phone), order(slack), announced)
	}
}
