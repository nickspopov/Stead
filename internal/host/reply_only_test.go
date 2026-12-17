package host_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/tasks"
)

// A desktop conversation that posts to Slack keeps its local origin: the posted thread is a
// reply-only binding, not a Slack route of the conversation.
func TestPostedReplyRouteKeepsDesktopConversationLocal(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create", "desktop")
	s, err := slack.New(slack.Config{BotToken: "xoxb-test", AppToken: "xapp-test", OwnerUserID: "U1", WorkspaceID: "T1", DBPath: filepath.Join(f.home, "slack.sqlite")}, f.e)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BindPostedRoute(ctx, local, "C1", "", "1712000000.000100"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if origin, err := f.h.Origin(ctx, local); err != nil || origin != host.OriginLocal {
		t.Fatalf("origin %q %v", origin, err)
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: local, Text: "still writable"}); err != nil {
		t.Fatalf("desktop input after slack.post: %v", err)
	}
	if err = os.MkdirAll(f.h.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.h.ArtifactDir, "report.txt")
	if err = os.WriteFile(staged, []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	if receipt, err := f.h.SendFile(ctx, local, staged, "Report"); err != nil || receipt == nil {
		t.Fatalf("local receipt %+v %v", receipt, err)
	}
	if list, err := f.h.LocalArtifacts(ctx, local); err != nil || len(list) != 1 {
		t.Fatalf("files.send must stay local: %+v %v", list, err)
	}
	if err = f.h.Deliver(ctx, tasks.Delivery{ID: "w1", ConversationID: local, Destination: local, Text: "background"}); err != nil {
		t.Fatal(err)
	}
	if destination, err := f.h.ResolveDestination(ctx, local); err != nil || destination != "" {
		t.Fatalf("destination %q %v", destination, err)
	}
	if f.slack.count() != 0 {
		t.Fatalf("local output reached Slack: %+v %+v", f.slack.sent, f.slack.files)
	}
}

// An older ledger (no reply_only column, Slack service not started) still answers origin checks.
func TestOriginReadsPreReplyOnlyLedger(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create", "desktop")
	routed := f.create(t, "create2", "slack")
	db, err := sql.Open("sqlite", filepath.Join(f.home, "slack.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE routes(id TEXT PRIMARY KEY, conversation TEXT NOT NULL, channel TEXT NOT NULL, thread TEXT NOT NULL);
CREATE TABLE outbox(id TEXT PRIMARY KEY, new_conversation TEXT NOT NULL DEFAULT '');
INSERT INTO routes VALUES('r1',?,'D1','1.0')`, routed)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if origin, err := f.h.Origin(ctx, local); err != nil || origin != host.OriginLocal {
		t.Fatalf("local origin %q %v", origin, err)
	}
	if origin, err := f.h.Origin(ctx, routed); err != nil || origin != host.OriginSlack {
		t.Fatalf("routed origin %q %v", origin, err)
	}
}
