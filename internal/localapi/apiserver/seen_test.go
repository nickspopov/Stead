package apiserver

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/store"
)

// What one client reports, every client reads; the change is announced once.
func TestSeenIsSharedByClients(t *testing.T) {
	d := startDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	phone, err := localclient.NewSocket(d.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer phone.Close()
	phone = phone.Profile(localapi.DefaultProfile)
	created, err := d.client.CreateConversation(ctx, "seen-create", localapi.CreateConversationPayload{Name: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.ConversationID
	attention := func(c *localclient.Client) localapi.Attention {
		t.Helper()
		list, err := c.Conversations(ctx, "", 50, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range list.Conversations {
			if row.ID == id {
				snapshot, err := c.Snapshot(ctx, id, 1)
				if err != nil || row.Attention == nil || !reflect.DeepEqual(row.Attention, snapshot.Conversation.Attention) {
					t.Fatalf("list %+v, snapshot %+v: %v", row.Attention, snapshot.Conversation.Attention, err)
				}
				return *row.Attention
			}
		}
		t.Fatal("not listed")
		return localapi.Attention{}
	}
	reply := func() int64 {
		t.Helper()
		run, _, err := d.host.Store.StartRunMessage(ctx, id, store.Message{Role: "user", Text: "q", Source: store.Source{Kind: "owner"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		final, err := d.host.Store.CompleteRun(ctx, run, store.Message{Role: "assistant", Text: "a"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return final
	}
	if got := attention(phone); got != (localapi.Attention{}) {
		t.Fatalf("a new conversation: %+v", got)
	}
	first, second := reply(), reply()
	if got := attention(phone); got.Reply == nil || got.Reply.MessageID != second || got.ReadFrom != first-1 {
		t.Fatalf("two replies: %+v %+v", got, got.Reply)
	}
	updates := phone.Subscribe(ctx, "")
	for u := range updates {
		if u.State == localclient.StateConnected {
			break
		}
	}
	report := func(r localapi.SeenReport) {
		t.Helper()
		if err := d.client.Seen(ctx, id, r); err != nil {
			t.Fatal(err)
		}
	}
	report(localapi.SeenReport{MessageID: first})
	if got := attention(phone); got.Reply == nil || got.Reply.MessageID != second {
		t.Fatalf("reply N cleared N+1: %+v", got)
	}
	itemSeen := func(message int64) bool {
		t.Helper()
		seen, err := phone.ItemSeen(ctx, id, "", message, 0)
		if err != nil {
			t.Fatal(err)
		}
		return seen
	}
	if !itemSeen(first) || itemSeen(second) {
		t.Fatal("only the first reply was seen")
	}
	report(localapi.SeenReport{MessageID: second})
	report(localapi.SeenReport{MessageID: second}) // announces nothing
	report(localapi.SeenReport{MessageID: first, FailedJob: 9})
	if got := attention(phone); got != (localapi.Attention{}) {
		t.Fatalf("seen on the other client: %+v", got)
	}
	d.hub.Observe(engine.Event{Kind: engine.EventReminderDue, ConversationID: id, At: time.Now()})
	announced := 0
	for u := range updates {
		if u.Event == nil || u.Event.ConversationID != id {
			continue
		}
		if u.Event.Kind == localapi.EventReminderDue {
			break
		}
		if u.Event.Kind == localapi.EventSnapshotInvalidate {
			announced++
		}
	}
	if announced != 2 {
		t.Fatalf("%d announcements, want one per change (2)", announced)
	}
	if err := d.client.Seen(ctx, "missing", localapi.SeenReport{MessageID: 1}); err == nil {
		t.Fatal("a report for an unknown conversation was accepted")
	}
	if err := d.client.Seen(ctx, id, localapi.SeenReport{MessageID: -1}); err == nil {
		t.Fatal("a negative position was accepted")
	}
}
