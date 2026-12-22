package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/service"
)

type testBanner struct{ title, body string }

func previewApp(t *testing.T, handler http.HandlerFunc) (*App, <-chan testBanner) {
	return previewAppSeen(t, handler, nil)
}

func previewAppSeen(t *testing.T, handler, seen http.HandlerFunc) (*App, <-chan testBanner) {
	t.Helper()
	dir := t.TempDir()
	socket, err := service.SocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close(); os.RemoveAll(filepath.Dir(socket)) })
	if err = os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A host from before shared read state, unless the test answers this route.
		if strings.HasSuffix(r.URL.Path, "/seen") && seen == nil {
			http.NotFound(w, r)
		} else if strings.HasSuffix(r.URL.Path, "/seen") {
			seen(w, r)
		} else {
			handler(w, r)
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	a := newApp("", filepath.Join(dir, "home"))
	a.ctx = t.Context()
	a.client, err = localclient.NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.client.Close)
	t.Cleanup(func() { a.shutdown(context.Background()) })
	a.emit = func(u Update) {
		b, _ := json.Marshal(u)
		if strings.Contains(string(b), "PRIVATE") {
			t.Error("preview in event bridge")
		}
	}
	banners := make(chan testBanner, 10)
	n := &a.notices
	n.enabled, n.seenWait = true, 0
	n.permission = func(request bool) string {
		if request {
			t.Error("unexpected prompt")
		}
		return "authorized"
	}
	n.post = func(_, title, body string, _ bool) { banners <- testBanner{title, body} }
	n.profileChanged(localapi.Profile{ID: "p", Name: "Rowan"})
	return a, banners
}

func feedNotice(a *App, kind, payload string) { feedProfile(a, "p", kind, payload) }

func feedProfile(a *App, profile, kind, payload string) {
	updates := make(chan localclient.Update, 1)
	updates <- localclient.Update{Event: &localapi.Event{Kind: kind, ProfileID: profile, ConversationID: "chat", Payload: []byte(payload)}}
	close(updates)
	a.forward(0, updates)
}

const ordinaryEvent = `{"run_id":"r","notice":"reply","status":"completed"}`
const manualEvent = `{"kind":"message","audience":"local","action_id":"action","action_seq":8,"run_id":"r"}`

func expectBanner(t *testing.T, banners <-chan testBanner, title, body string) {
	t.Helper()
	select {
	case got := <-banners:
		if got != (testBanner{title, body}) {
			t.Fatalf("got %#v, want %q / %q", got, title, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no banner")
	}
}

func TestDeniedNotificationNeverPosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp("", filepath.Join(t.TempDir(), "home"))
		a.ctx = t.Context()
		a.emit = func(Update) {}
		a.notices.enabled = true
		a.client = &localclient.Client{} // A lookup would fail this test.
		a.notices.post = func(_, _, _ string, _ bool) { t.Error("posted without permission") }
		for _, status := range []string{"denied", "unavailable", "off"} {
			a.notices.permission = func(bool) string { return status }
			for _, on := range []bool{false, true} {
				a.notices.previews = on
				feedNotice(a, "resident.reply", manualEvent)
				synctest.Wait()
			}
		}
		if len(a.notices.routes) != 0 {
			t.Fatal("kept an undelivered route")
		}
	})
}

func TestPreviewPrivacy(t *testing.T) {
	if !previewsSupported() {
		t.Skip("requires macOS Markdown support")
	}
	var calls atomic.Int32
	a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/v1/profiles/p/conversations/chat/chat" {
			// Correct sequence, wrong action id. Neither the quote nor the text is safe.
			json.NewEncoder(w).Encode(localapi.ChatPage{ConversationID: "chat", Items: []localapi.ChatItem{{Kind: "message", Audience: "local", RunID: "r", Key: "a:8", ActionSeq: 8, ActionID: "other", Text: &localapi.BoundedText{Text: "PRIVATE"}}}})
			return
		}
		json.NewEncoder(w).Encode(localapi.NotificationPreview{ConversationID: "neighbor", RunID: "r", Title: "PRIVATE", Origin: "local", Status: "completed", Text: &localapi.BoundedText{Text: "PRIVATE"}})
	})
	a.notices.previews = false
	feedNotice(a, "run.finished", ordinaryEvent)
	expectBanner(t, banners, "Rowan", "New reply")
	a.notices.previews = true

	if calls.Load() != 0 {
		t.Fatal("private mode looked up content")
	}
	feedNotice(a, "resident.reply", strings.Replace(manualEvent, "local", "slack", 1))
	feedNotice(a, "run.finished", `{"run_id":"r","status":"completed"}`)
	feedNotice(a, "message.appended", `{"role":"assistant","id":1}`)
	if a.notices.pending != 0 || len(banners) != 0 {
		t.Fatal("ineligible event")
	}
	feedNotice(a, "resident.reply", manualEvent)
	expectBanner(t, banners, "Rowan", "New reply")
	feedNotice(a, "run.finished", ordinaryEvent)
	expectBanner(t, banners, "Rowan", "New reply")
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestPreviewInvalidatedDuringLookup(t *testing.T) {
	if !previewsSupported() {
		t.Skip("requires macOS Markdown support")
	}
	for _, reason := range []string{"opt-out", "home", "disconnect"} {
		t.Run(reason, func(t *testing.T) {
			started, cancelled := make(chan struct{}), make(chan struct{})
			a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-r.Context().Done()
				close(cancelled)
			})
			feedNotice(a, "run.finished", ordinaryEvent)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no read")
			}
			// The stream and settings are not held behind the read.
			switch reason {
			case "opt-out":
				if _, err := a.SetNotificationPreviews(false); err != nil {
					t.Fatal(err)
				}
			case "home":
				_ = a.attach(filepath.Join(t.TempDir(), "missing"))
			case "disconnect":
				stream := make(chan localclient.Update, 1)
				stream <- localclient.Update{State: localclient.StateReconnecting}
				close(stream)
				a.forward(0, stream)
			}
			select {
			case <-cancelled:
			case <-time.After(5 * time.Second):
				t.Fatal("read not cancelled")
			}
			if len(banners) != 0 {
				t.Fatal("stale banner")
			}
			if reason == "opt-out" {
				feedNotice(a, "run.finished", ordinaryEvent)
				expectBanner(t, banners, "Rowan", "New reply")
			}
		})
	}
}

func TestNotificationBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp("", filepath.Join(t.TempDir(), "home"))
		a.ctx = t.Context()
		a.emit = func(Update) {}
		a.notices.enabled = true
		a.notices.previews = false
		resume := make(chan struct{})
		a.notices.permission = func(bool) string { <-resume; return "authorized" }
		posted := 0
		a.notices.post = func(_, _, _ string, _ bool) { posted++ }
		for i := range 12 {
			feedNotice(a, "run.finished", strings.Replace(ordinaryEvent, `"r"`, fmt.Sprintf(`"r%d"`, i), 1))
		}
		close(resume)
		synctest.Wait()
		if posted != 12 {
			t.Fatalf("only %d of 12 notifications posted", posted)
		}
	})
}

// A banner says what no device has shown yet; when the host cannot tell, it is posted.
func TestNothingPostedForWhatWasSeenElsewhere(t *testing.T) {
	var left atomic.Value
	a, banners := previewAppSeen(t, http.NotFound, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/profiles/p/conversations/chat/seen" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(left.Load().(localapi.SeenReply))
	})
	a.notices.previews = false
	const failedEvent = `{"run_id":"r","notice":"failed","status":"failed"}`
	const finalEvent = `{"kind":"final","audience":"local","message_id":20,"run_id":"r"}`
	reply := func(message, action int64) localapi.SeenReply {
		return localapi.SeenReply{Attention: localapi.Attention{Reply: &localapi.ReplyMark{MessageID: message, ActionSeq: action}}, LastRun: "r"}
	}
	for _, c := range []struct {
		name, kind, event string
		left              localapi.SeenReply
		posted            string
	}{
		{"seen reply", "run.finished", ordinaryEvent, localapi.SeenReply{LastRun: "r"}, ""},
		{"unseen reply", "run.finished", ordinaryEvent, reply(9, 0), "New reply"},
		{"seen failure", "run.finished", failedEvent, localapi.SeenReply{LastRun: "r"}, ""},
		{"unseen failure", "run.finished", failedEvent, localapi.SeenReply{Attention: localapi.Attention{FailedRun: "r"}, LastRun: "r"}, "Run failed"},
		{"failure superseded unseen", "run.finished", failedEvent, localapi.SeenReply{LastRun: "next"}, "Run failed"},
		{"seen action, unseen final", "resident.reply", manualEvent, reply(20, 0), ""},
		{"unseen action", "resident.reply", manualEvent, reply(0, 8), "New reply"},
		{"unseen newer action", "resident.reply", manualEvent, reply(0, 9), "New reply"},
		{"seen final, unseen action", "resident.reply", finalEvent, reply(0, 8), ""},
		{"unseen final", "resident.reply", finalEvent, reply(20, 0), "New reply"},
	} {
		left.Store(c.left)
		feedNotice(a, c.kind, c.event)
		if c.posted != "" {
			expectBanner(t, banners, "Rowan", c.posted)
			a.mu.Lock()
			clear(a.notices.routes)
			a.mu.Unlock()
			continue
		}
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			a.mu.Lock()
			routes := len(a.notices.routes)
			a.mu.Unlock()
			if len(banners) != 0 {
				t.Fatalf("%s: posted", c.name)
			}
			if routes == 0 {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: undecided", c.name)
			}
		}
	}
}
