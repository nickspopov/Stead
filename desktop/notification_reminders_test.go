package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

func TestReminderBanners(t *testing.T) {
	var mu sync.Mutex
	reminders := []localapi.ShownReminder{{Reminder: localapi.Reminder{ID: "r1", Text: "Decide on\nthe export", ShownAt: time.Unix(100, 0), Revision: 2}, ConversationID: "chat", Title: "Export"}}
	reads := make(chan struct{}, 20)
	a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/profiles":
			json.NewEncoder(w).Encode(localapi.ProfileList{Profiles: []localapi.Profile{{ID: "p", Name: "Rowan", State: "running"}, {ID: "off", Name: "Off", State: "stopped"}}})
		case "/v1/profiles/p/reminders":
			json.NewEncoder(w).Encode(localapi.ReminderList{Reminders: reminders})
			reads <- struct{}{}
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
		}
	})
	quiet := func() {
		t.Helper()
		select {
		case <-reads:
		case <-time.After(5 * time.Second):
			t.Fatal("the list was not read")
		}
		time.Sleep(50 * time.Millisecond)
		if len(banners) != 0 {
			t.Fatalf("repeated banner %v", <-banners)
		}
	}
	connect := func() {
		updates := make(chan localclient.Update, 1)
		updates <- localclient.Update{State: localclient.StateConnected}
		close(updates)
		a.forward(0, updates)
	}
	title, body := "Rowan", "Reminder"
	if previewsSupported() {
		a.notices.previews = true
		title, body = "Rowan · Export", "Reminder: Decide on the export"
	}
	// It became due while the window was away.
	connect()
	expectBanner(t, banners, title, body)
	<-reads
	// The same showing is not announced again, by an event or a reconnect.
	feedNotice(a, localapi.EventReminderDue, `{"reminder_id":"r1"}`)
	quiet()
	// Nor is it when a lost Kick off message shows the card again.
	mu.Lock()
	reminders[0].Revision = 4
	mu.Unlock()
	connect()
	quiet()
	// Moving the conversation to Background keeps the click of its reminder.
	a.mu.Lock()
	a.notices.cancelConversation("p", "chat")
	routes := len(a.notices.routes)
	a.mu.Unlock()
	if routes != 1 {
		t.Fatal("lost the reminder's route")
	}
	// A new showing after a snooze is; without previews it names nothing.
	mu.Lock()
	reminders[0].ShownAt = time.Unix(50, 0) // the clock was set back meanwhile
	mu.Unlock()
	a.notices.previews = false
	feedNotice(a, localapi.EventReminderDue, `{"reminder_id":"r1"}`)
	expectBanner(t, banners, "Rowan", "Reminder")
	<-reads
	// Off means off.
	a.mu.Lock()
	a.notices.enabled = false
	a.mu.Unlock()
	mu.Lock()
	reminders[0].ShownAt = time.Unix(300, 0)
	mu.Unlock()
	feedNotice(a, localapi.EventReminderDue, `{"reminder_id":"r1"}`)
	time.Sleep(50 * time.Millisecond)
	if len(banners) != 0 || len(reads) != 0 {
		t.Fatal("announced while notifications are off")
	}
}
