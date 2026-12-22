package main

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

func TestNotificationPreference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "home")
	a := newApp("", path)
	requests := 0
	status := "denied"
	a.notices.permission = func(request bool) string {
		if request {
			requests++
		}
		return status
	}
	if got := a.NotificationStatus(); got.Enabled || requests != 0 {
		t.Fatal(got, requests)
	}
	for _, status = range []string{"denied", "unavailable", "authorized"} {
		got, err := a.SetNotifications(true)
		if err != nil || got.Status != status || got.Enabled != (status == "authorized") || newApp("", path).notices.enabled != got.Enabled {
			t.Fatal(got, err)
		}
	}
	a.notificationFailure()
	if got := a.NotificationStatus(); !got.Enabled || got.Status != "unavailable" || requests != 3 {
		t.Fatal(got, requests)
	}
	if got, err := a.SetNotifications(false); err != nil || got.Enabled || newApp("", path).notices.enabled || requests != 3 {
		t.Fatal(got, err, requests)
	}
}

func TestLateNotificationPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home")
	a := newApp("", path)
	prompt, allow, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a.notices.permission = func(bool) string { close(prompt); <-allow; return "authorized" }
	go func() {
		defer close(done)
		if got, err := a.SetNotifications(true); err != nil || got.Enabled {
			t.Error(got, err)
		}
	}()
	<-prompt
	if _, err := a.SetNotifications(false); err != nil {
		t.Fatal(err)
	}
	close(allow)
	<-done
	if a.notices.enabled || newApp("", path).notices.enabled {
		t.Fatal("late permission undid opt-out")
	}
}

func TestNotificationStream(t *testing.T) {
	synctest.Test(t, testNotificationStream)
}

func testNotificationStream(t *testing.T) {
	a := newApp("", filepath.Join(t.TempDir(), "home"))
	a.ctx = t.Context()
	a.notices.permission = func(bool) string { return "authorized" }
	a.generation = 3
	a.emit = func(Update) {}
	n := &a.notices
	n.profileChanged(localapi.Profile{ID: "p", Name: "Pilot"})
	n.profileChanged(localapi.Profile{ID: "q", Name: "Old name"})
	type banner struct {
		title, body string
		reading     bool
	}
	var got []banner
	var tokens []string
	n.post = func(token, title, body string, reading bool) {
		got = append(got, banner{title, body, reading})
		tokens = append(tokens, token)
	}
	event := func(g uint64, profile, kind, payload string) {
		stream := make(chan localclient.Update, 2)
		stream <- localclient.Update{State: "connected"}
		stream <- localclient.Update{Event: &localapi.Event{ProfileID: profile, ConversationID: "chat", Kind: kind, Payload: []byte(payload)}}
		close(stream)
		a.forward(g, stream)
		synctest.Wait()
	}
	const reply = `{"notice":"reply","status":"completed","run_id":"r","content":"secret"}`
	event(3, "p", "run.finished", reply)
	event(3, "q", "profile.changed", `{"id":"q","name":"Quill"}`)
	n.enabled = true
	a.ReadingChat(3, "p", "chat")
	a.ReadingChat(2, "q", "chat")
	event(2, "p", "run.finished", reply)
	event(3, "p", "message.appended", `{"role":"assistant"}`)
	event(3, "p", "run.finished", `{"status":"completed","run_id":"r"}`)
	event(3, "p", "run.finished", `{"notice":"failed","status":"cancelled","run_id":"r"}`)
	event(3, "p", "resident.reply", `{"kind":"message","action_id":"a","audience":"slack"}`)
	event(3, "p", "resident.reply", `{"kind":"reaction","action_id":"a","audience":"local"}`)
	event(3, "p", "run.finished", reply)
	event(3, "q", "run.finished", `{"notice":"failed","status":"failed","run_id":"r","error":"private"}`)
	event(3, "q", "resident.reply", `{"kind":"message","action_id":"a","action_seq":1,"run_id":"r","audience":"local"}`)
	event(3, "q", "resident.reply", `{"kind":"final","message_id":4,"run_id":"r","audience":"local"}`)
	want := []banner{{"Pilot", "New reply", true}, {"Quill", "Run failed", false}, {"Quill", "New reply", false}, {"Quill", "New reply", false}}
	if len(got) != len(want) || len(n.routes) != len(want) {
		t.Fatal(got)
	}
	for i, b := range got {
		if b != want[i] {
			t.Fatal(i, b)
		}
	}
	if n.routes[tokens[2]] != (noticeTarget{Generation: 3, ProfileID: "q", ConversationID: "chat"}) {
		t.Fatal(n.routes)
	}
	event(3, "p", "profile.changed", `{"id":"p","state":"archived"}`)
	if len(n.routes) != 3 {
		t.Fatal(n.routes)
	}
	a.notificationClick(tokens[0])
	_ = a.attach(filepath.Join(t.TempDir(), "missing"))
	if len(n.routes) != 0 || n.reading != (noticeTarget{}) || n.profiles != nil {
		t.Fatal("attach retained previous home")
	}
	a.notificationClick(tokens[2]) // stale click cannot reach the window
}
