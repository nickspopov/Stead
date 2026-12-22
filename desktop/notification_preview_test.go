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

// Permission revoked during the last read still stops the banner.
func TestPermissionRevokedDuringSeenRead(t *testing.T) {
	var revoked atomic.Bool
	a, banners := previewAppSeen(t, http.NotFound, func(w http.ResponseWriter, _ *http.Request) {
		revoked.Store(true)
		json.NewEncoder(w).Encode(localapi.SeenItem{})
	})
	a.notices.permission = func(bool) string {
		if revoked.Load() {
			return "denied"
		}
		return "authorized"
	}
	feedNotice(a, "run.finished", ordinaryEvent)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		a.mu.Lock()
		routes := len(a.notices.routes)
		a.mu.Unlock()
		if routes == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("undecided")
		}
	}
	if !revoked.Load() || len(banners) != 0 {
		t.Fatal("posted after permission was revoked")
	}
}

// A banner says what no device has shown yet; the question names the item, so
// something newer and unseen does not make a seen item news.
func TestNothingPostedForWhatWasSeenElsewhere(t *testing.T) {
	const failedEvent = `{"run_id":"r","notice":"failed","status":"failed"}`
	const finalEvent = `{"kind":"final","audience":"local","message_id":20,"run_id":"r"}`
	var seen atomic.Bool
	asked := make(chan string, 1)
	a, banners := previewAppSeen(t, http.NotFound, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/profiles/p/conversations/chat/seen" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(localapi.SeenItem{Seen: seen.Load()})
		asked <- r.URL.RawQuery
	})
	a.notices.previews = false
	for _, c := range []struct{ kind, event, query, body string }{
		{"run.finished", ordinaryEvent, "action_seq=0&message_id=0&run=r", "New reply"},
		{"run.finished", failedEvent, "action_seq=0&message_id=0&run=r", "Run failed"},
		{"resident.reply", manualEvent, "action_seq=8&message_id=0&run=r", "New reply"},
		{"resident.reply", finalEvent, "action_seq=0&message_id=20&run=r", "New reply"},
	} {
		seen.Store(false)
		feedNotice(a, c.kind, c.event)
		expectBanner(t, banners, "Rowan", c.body)
		if got := <-asked; got != c.query {
			t.Fatalf("asked %s, want %s", got, c.query)
		}
		a.mu.Lock()
		clear(a.notices.routes)
		a.mu.Unlock()
		seen.Store(true)
		feedNotice(a, c.kind, c.event)
		<-asked
		// The route goes with the decision not to post.
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			a.mu.Lock()
			routes := len(a.notices.routes)
			a.mu.Unlock()
			if routes == 0 {
				break
			}
			if time.Now().After(end) {
				t.Fatal("undecided")
			}
		}
		if len(banners) != 0 {
			t.Fatal("posted what was seen")
		}
	}
}
