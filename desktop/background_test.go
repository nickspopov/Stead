package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestBackgroundNotificationsSuppressed(t *testing.T) {
	// 1. parseNotice ignores run.finished with background: true even if notice were present.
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

	// 2. In-flight toggle race: if NotificationPreview reports background=true, preparePreview posts NO banner (not even generic).
	a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(localapi.NotificationPreview{
			ConversationID: "c-race",
			RunID:          "r-race",
			Status:         "completed",
			Origin:         localapi.OriginLocal,
			Background:     true,
		})
	})
	a.notices.previews = true
	a.observeNotice(a.generation, &localapi.Event{
		Kind:           localapi.EventRunFinished,
		ProfileID:      localapi.DefaultProfile,
		ConversationID: "c-race",
		Payload:        json.RawMessage(`{"run_id":"r-race","status":"completed","notice":"reply"}`),
	})
	select {
	case b := <-banners:
		t.Fatalf("unexpected banner for background conversation: %+v", b)
	case <-time.After(150 * time.Millisecond):
	}

	// 3. Previews disabled + Background event: still posts NO generic banner.
	a.notices.previews = false
	a.observeNotice(a.generation, &localapi.Event{
		Kind:           localapi.EventRunFinished,
		ProfileID:      localapi.DefaultProfile,
		ConversationID: "c-bg-nopreview",
		Payload:        json.RawMessage(`{"run_id":"r-np","status":"completed","notice":"reply","background":true}`),
	})
	select {
	case b := <-banners:
		t.Fatalf("unexpected generic banner with previews disabled: %+v", b)
	case <-time.After(150 * time.Millisecond):
	}
}
