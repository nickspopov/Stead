//go:build darwin

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

// Synthetic events and daemon responses through the real socket client.
// Permission and the handoff to Notification Center are mocked.
func TestNotificationExamples(t *testing.T) {
	if _, ok := markdownPlain("test"); !ok {
		t.Skip("requires macOS 12 Markdown support")
	}
	a, banners := previewApp(t, func(w http.ResponseWriter, r *http.Request) {
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/v1/profiles/q/conversations/chat/runs/r/notification-preview":
			out.Encode(localapi.NotificationPreview{ConversationID: "chat", Origin: "local", RunID: "r", Status: "completed", Title: "Schedule", Text: &localapi.BoundedText{Text: "Tomorrow."}})
		case "/v1/profiles/p/conversations/chat/runs/r/notification-preview":
			out.Encode(localapi.NotificationPreview{ConversationID: "chat", Origin: "local", RunID: "r", Status: "completed", Title: "Release notes", Text: &localapi.BoundedText{Text: "**Ready.** See [the report](https://hidden.example/PRIVATE) for `v2`."}})
		case "/v1/profiles/p/conversations/chat/runs/bad/notification-preview":
			out.Encode(localapi.NotificationPreview{ConversationID: "chat", Origin: "local", RunID: "bad", Status: "failed", Title: "Release notes", Text: &localapi.BoundedText{Text: "PRIVATE"}})
		case "/v1/profiles/p/conversations/chat/chat":
			key := r.URL.Query().Get("around")
			item := localapi.ChatItem{Kind: "message", Audience: "local", Key: key, RunID: "r", ActionID: "action", ActionSeq: 8, Text: &localapi.BoundedText{Text: "**\u0413\u043e\u0442\u043e\u0432\u043e** \U0001F469\u200D\U0001F4BB\n\n[\u041e\u0442\u0447\u0451\u0442](https://hidden.example/PRIVATE)"}, Quote: &localapi.ChatQuote{Text: "PRIVATE"}}
			if key == "a:9" {
				item = localapi.ChatItem{Kind: "message", Audience: "local", Key: key, RunID: "r", ActionID: "image", ActionSeq: 9, Artifacts: []localapi.Artifact{{Name: "PRIVATE"}}, Quote: &localapi.ChatQuote{Text: "PRIVATE"}}
			} else if key == "f:23" {
				item = localapi.ChatItem{Kind: "final", Audience: "local", Key: key, RunID: "r2", MessageID: 23, Text: &localapi.BoundedText{Text: "All checks passed."}}
			} else if key != "a:8" {
				t.Error("wrong item key")
			}
			if r.URL.Query().Get("limit") != "1" {
				t.Error("requested adjacent messages")
			}
			out.Encode(localapi.ChatPage{ConversationID: "chat", Items: []localapi.ChatItem{item}})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	a.notices.profileChanged(localapi.Profile{ID: "q", Name: "Rowan"})
	for _, tc := range []struct{ name, kind, payload, title, body string }{
		{"ordinary", "run.finished", ordinaryEvent, "Rowan · Release notes", "Ready. See the report for v2."},
		{"Manual", "resident.reply", manualEvent, "Rowan · Resident", "\u0413\u043e\u0442\u043e\u0432\u043e \U0001F469\u200D\U0001F4BB \u041e\u0442\u0447\u0451\u0442"},
		{"image only", "resident.reply", `{"kind":"message","run_id":"r","action_id":"image","action_seq":9,"audience":"local"}`, "Rowan · Resident", "Sent media"},
		{"Auto", "resident.reply", `{"kind":"final","run_id":"r2","message_id":23,"audience":"local"}`, "Rowan · Resident", "All checks passed."},
		{"failure", "run.finished", `{"notice":"failed","status":"failed","run_id":"bad"}`, "Rowan · Release notes", "Run failed"},
	} {
		feedNotice(a, tc.kind, tc.payload)
		expectBanner(t, banners, tc.title, tc.body)
		t.Logf(`%s: title=%q subtitle="" body=%q`, tc.name, tc.title, tc.body)
	}
	// Same display name, conversation ID and run ID; only profile ID differs.
	feedProfile(a, "q", "run.finished", ordinaryEvent)
	expectBanner(t, banners, "Rowan · Schedule", "Tomorrow.")
}
