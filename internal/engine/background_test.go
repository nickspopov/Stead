package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nickspopov/stead/internal/sessions"
)

func TestBackgroundConversationSuppressesRunNoticesAndStampsEvents(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	seen := &recorder{}
	e.Provider, e.Observer = reviewProvider(noticeProvider), seen
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.SetConversationBackground(ctx, id, true); err != nil {
		t.Fatal(err)
	}

	// Both completed reply and failed run must suppress Notice and stamp Background=true.
	for _, tc := range []struct{ text, status string }{
		{"question", "completed"},
		{"fail", "failed"},
	} {
		seen.events = nil
		_, _ = e.RespondInput(ctx, id, "", tc.text)
		var sawStart, sawFinish bool
		for _, ev := range seen.events {
			if ev.ConversationID != id {
				continue
			}
			switch ev.Kind {
			case EventRunStarted:
				sawStart = true
				if !ev.Background {
					t.Fatalf("%s run.started missing Background=true", tc.text)
				}
			case EventRunFinished:
				sawFinish = true
				if !ev.Background || ev.Status != tc.status || ev.Notice != "" {
					t.Fatalf("%s run.finished = %+v; want Background=true status=%s notice=''", tc.text, ev, tc.status)
				}
			}
		}
		if !sawStart || !sawFinish {
			t.Fatalf("%s missing run events: start=%v finish=%v", tc.text, sawStart, sawFinish)
		}
	}

	// Opting out restores normal NoticeReply and NoticeFailed.
	if err := e.Store.SetConversationBackground(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	seen.events = nil
	_, _ = e.RespondInput(ctx, id, "", "question")
	if status, notice := lastFinish(t, seen); status != "completed" || notice != NoticeReply {
		t.Fatalf("after opt-out completed: status=%q notice=%q", status, notice)
	}
	seen.events = nil
	_, _ = e.RespondInput(ctx, id, "", "fail")
	if status, notice := lastFinish(t, seen); status != "failed" || notice != NoticeFailed {
		t.Fatalf("after opt-out failed: status=%q notice=%q", status, notice)
	}
}

func TestSessionsCreateBackgroundFlagAndNoPeerSilenceRPC(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	caller, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw := sessionCall(t, e, caller, "sessions.create", map[string]any{"name": "bg-delegated", "background": true})
	var resp struct {
		Session sessions.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Session.Background {
		t.Fatalf("sessions.create(background=true) returned Background=false")
	}
	bg, err := e.Store.ConversationBackground(ctx, resp.Session.ID)
	if err != nil || !bg {
		t.Fatalf("store ConversationBackground = %v, %v; want true, nil", bg, err)
	}
	// Default background is false.
	rawDefault := sessionCall(t, e, caller, "sessions.create", map[string]any{"name": "fg-delegated"})
	var respDef struct {
		Session sessions.Session `json:"session"`
	}
	if err := json.Unmarshal(rawDefault, &respDef); err != nil {
		t.Fatal(err)
	}
	if respDef.Session.Background {
		t.Fatalf("sessions.create default returned Background=true")
	}
	// No peer RPC exists to silence an existing owner conversation.
	if _, err := e.sessionCapability(ctx, caller, "sessions.background", json.RawMessage(`{"id":"`+caller+`","background":true}`)); err == nil {
		t.Fatalf("expected unknown capability error for sessions.background")
	}
}
