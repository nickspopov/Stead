package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestBackgroundNotificationsSuppressed(t *testing.T) {
	// 1. parseNotice ignores run.finished with background: true.
	for _, payload := range []string{
		`{"run_id":"r1","status":"completed","notice":"reply","background":true}`,
		`{"run_id":"r2","status":"failed","notice":"failed","background":true}`,
		`{"run_id":"r3","status":"completed","background":true}`,
	} {
		n := parseNotice(&localapi.Event{
			Kind:           localapi.EventRunFinished,
			ProfileID:      localapi.DefaultProfile,
			ConversationID: "c-bg",
			Payload:        json.RawMessage(payload),
		})
		if n.run != "" {
			t.Fatalf("parseNotice(%s) = %+v; want empty", payload, n)
		}
	}

	// 2. Mute during in-flight preview (stale foreground response AND error/timeout) cancels delivery.
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"stale foreground preview", http.StatusOK},
		{"preview error", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				if tc.status != http.StatusOK {
					http.Error(w, "boom", tc.status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(localapi.NotificationPreview{
					ConversationID: "c-race",
					RunID:          "r-race",
					Status:         "completed",
					Origin:         localapi.OriginLocal,
					Title:          "Stale title",
					Text:           &localapi.BoundedText{Text: "Stale body"},
				})
			})
			a.notices.previews = true
			a.mu.Lock()
			a.observeNotice(a.generation, &localapi.Event{
				Kind:           localapi.EventRunFinished,
				ProfileID:      localapi.DefaultProfile,
				ConversationID: "c-race",
				Payload:        json.RawMessage(`{"run_id":"r-race","status":"completed","notice":"reply"}`),
			})
			a.mu.Unlock()
			<-entered
			// Mute arrives while preview fetch is in flight.
			a.mu.Lock()
			a.observeNotice(a.generation, &localapi.Event{
				Kind:           localapi.EventSnapshotInvalidate,
				ProfileID:      localapi.DefaultProfile,
				ConversationID: "c-race",
				Payload:        json.RawMessage(`{"reason":"background_enabled","sections":["conversations","snapshot"]}`),
			})
			a.mu.Unlock()
			close(release)
			a.shutdown(t.Context())
			select {
			case b := <-banners:
				t.Fatalf("unexpected banner after mute: %+v", b)
			default:
			}
		})
	}

	// 3. Previews disabled + mute during permission check cancels generic banner.
	permEntered := make(chan struct{})
	permRelease := make(chan struct{})
	a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("preview should not be fetched when previews are disabled")
	})
	a.notices.previews = false
	a.notices.permission = func(bool) string {
		close(permEntered)
		<-permRelease
		return "authorized"
	}
	a.mu.Lock()
	a.observeNotice(a.generation, &localapi.Event{
		Kind:           localapi.EventRunFinished,
		ProfileID:      localapi.DefaultProfile,
		ConversationID: "c-np",
		Payload:        json.RawMessage(`{"run_id":"r-np","status":"completed","notice":"reply"}`),
	})
	a.mu.Unlock()
	<-permEntered
	a.mu.Lock()
	a.observeNotice(a.generation, &localapi.Event{
		Kind:           localapi.EventSnapshotInvalidate,
		ProfileID:      localapi.DefaultProfile,
		ConversationID: "c-np",
		Payload:        json.RawMessage(`{"reason":"background_enabled","sections":["conversations","snapshot"]}`),
	})
	a.mu.Unlock()
	close(permRelease)
	a.shutdown(t.Context())
	select {
	case b := <-banners:
		t.Fatalf("unexpected generic banner after mute with previews disabled: %+v", b)
	default:
	}
}
