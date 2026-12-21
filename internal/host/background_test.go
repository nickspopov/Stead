package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/store"
)

func TestSetConversationBackgroundRootsAndRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	if err := f.h.Store.ImportArchive(ctx, []store.ArchiveConversation{{ID: "old-chat", Messages: []store.Message{{Role: "user", Text: "archived", CreatedNS: 1}}}}); err != nil {
		t.Fatal(err)
	}

	// Create a managed local root with Background=true.
	r, err := f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "create-bg", Name: "bg-root", Background: true})
	if err != nil || r.Status != host.ReceiptSettled {
		t.Fatalf("CreateLocalConversation bg = %+v, %v", r, err)
	}
	bg, err := f.h.Store.ConversationBackground(ctx, r.ConversationID)
	if err != nil || !bg {
		t.Fatalf("created bg-root background = %v, %v; want true, nil", bg, err)
	}

	// Toggle off and back on (idempotent by RequestID).
	rOff, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-off", ConversationID: r.ConversationID, Background: false})
	if err != nil || rOff.Status != host.ReceiptSettled || rOff.Duplicate {
		t.Fatalf("SetConversationBackground false = %+v, %v", rOff, err)
	}
	rOffDup, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-off", ConversationID: r.ConversationID, Background: false})
	if err != nil || !rOffDup.Duplicate {
		t.Fatalf("duplicate SetConversationBackground = %+v, %v; want Duplicate=true", rOffDup, err)
	}
	if bg, err := f.h.Store.ConversationBackground(ctx, r.ConversationID); err != nil || bg {
		t.Fatalf("after toggle off: background = %v, %v; want false, nil", bg, err)
	}

	// Legacy local root (not in session catalog) and Slack root can both be moved to Background.
	legacy, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-legacy", ConversationID: legacy, Background: true}); err != nil {
		t.Fatalf("SetConversationBackground legacy = %v", err)
	}
	if bg, err := f.h.Store.ConversationBackground(ctx, legacy); err != nil || !bg {
		t.Fatalf("legacy background = %v, %v; want true, nil", bg, err)
	}

	slackConv, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, slackConv)
	if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-slack", ConversationID: slackConv, Background: true}); err != nil {
		t.Fatalf("SetConversationBackground slack = %v", err)
	}
	if bg, err := f.h.Store.ConversationBackground(ctx, slackConv); err != nil || !bg {
		t.Fatalf("slack background = %v, %v; want true, nil", bg, err)
	}

	// Child conversation is read-only.
	child, err := f.h.Tasks.Spawn(ctx, r.ConversationID, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-child", ConversationID: child.ID, Background: true}); !errors.Is(err, host.ErrReadOnly) {
		t.Fatalf("child SetConversationBackground = %v; want ErrReadOnly", err)
	}

	// Archive is refused.
	if _, err := f.h.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: "bg-archive", ConversationID: store.ArchiveConversationID("old-chat"), Background: true}); err == nil {
		t.Fatalf("expected error for archive SetConversationBackground")
	}
}
