package apiserver

import (
	"context"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func TestBackgroundCommandAndSSEFrames(t *testing.T) {
	// SSE frames carry background: true on run and job events.
	frameRun, err := eventFrame(engine.Event{
		Kind:           engine.EventRunFinished,
		ConversationID: "c1",
		RunID:          "r1",
		Status:         "failed",
		Background:     true,
	}, localapi.DefaultProfile, "inst:1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frameRun, `"background":true`) || strings.Contains(frameRun, `"notice"`) {
		t.Fatalf("unexpected run.finished frame: %s", frameRun)
	}
	frameJob, err := eventFrame(engine.Event{
		Kind:           localapi.EventJobOccurred,
		ConversationID: "c1",
		JobID:          "j1",
		OccurrenceID:   "o1",
		Status:         "failed",
		Background:     true,
	}, localapi.DefaultProfile, "inst:2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frameJob, `"background":true`) {
		t.Fatalf("unexpected job.occurred frame: %s", frameJob)
	}

	// Live apiserver round-trip: create, list, toggle background, notification preview.
	d := startDaemon(t)
	ctx := context.Background()
	created, err := d.client.CreateConversation(ctx, "req-bg-create", localapi.CreateConversationPayload{Name: "bg-api", Background: true})
	if err != nil || created.Status != localapi.ReceiptSettled {
		t.Fatalf("CreateConversation = %+v, %v", created, err)
	}
	list, err := d.client.Conversations(ctx, "", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	var found *localapi.Conversation
	for i := range list.Conversations {
		if list.Conversations[i].ID == created.ConversationID {
			found = &list.Conversations[i]
		}
	}
	if found == nil || !found.Background {
		t.Fatalf("listed conversation = %+v; want Background=true", found)
	}

	// Toggle off via SetBackground.
	rec, err := d.client.SetBackground(ctx, "req-bg-off", created.ConversationID, false)
	if err != nil || rec.Status != localapi.ReceiptSettled || rec.Type != localapi.CommandConversationBackground {
		t.Fatalf("SetBackground false = %+v, %v", rec, err)
	}
	snap, err := d.client.Snapshot(ctx, created.ConversationID, 10)
	if err != nil || snap.Conversation.Background {
		t.Fatalf("Snapshot after toggle off = %+v, %v; want Background=false", snap.Conversation, err)
	}

	// Toggle back on and verify notification preview reports Background=true and omits Text.
	recOn, err := d.client.SetBackground(ctx, "req-bg-on", created.ConversationID, true)
	if err != nil || recOn.Status != localapi.ReceiptSettled {
		t.Fatalf("SetBackground true = %+v, %v", recOn, err)
	}
	runID, _, err := d.host.Store.StartRunMessage(ctx, created.ConversationID, store.Message{Role: "user", Text: "hello", Source: store.Source{Kind: "owner", Via: "local"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.host.Store.FinishRun(ctx, runID, "completed", &store.Message{Role: "assistant", Text: "secret reply", Source: store.Source{Kind: "assistant"}}); err != nil {
		t.Fatal(err)
	}
	preview, err := d.client.NotificationPreview(ctx, created.ConversationID, runID)
	if err != nil {
		t.Fatalf("NotificationPreview: %v", err)
	}
	if !preview.Background || preview.Text != nil {
		t.Fatalf("NotificationPreview = %+v; want Background=true and Text=nil", preview)
	}
}
