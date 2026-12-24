package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestConversationBackgroundPersistenceAndMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")

	// Legacy database without conversations.background column.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL); INSERT INTO conversations(id) VALUES ('legacy-1');`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer s.Close()

	bg, err := s.ConversationBackground(ctx, "legacy-1")
	if err != nil || bg {
		t.Fatalf("legacy-1 background = %v, %v; want false, nil", bg, err)
	}

	if err := s.CreateConversationWithState(ctx, "bg-1", "sessions/v1/catalog", json.RawMessage(`{"schema":1,"sessions":[]}`), true, nil); err != nil {
		t.Fatalf("CreateConversationWithState: %v", err)
	}
	if err := s.SetConversationBackground(ctx, "legacy-1", true); err != nil {
		t.Fatalf("SetConversationBackground true: %v", err)
	}
	if err := s.SetConversationBackground(ctx, "missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetConversationBackground missing = %v; want ErrNotFound", err)
	}

	// Reopen to verify durability across restart.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()

	for _, id := range []string{"legacy-1", "bg-1"} {
		bg, err := s.ConversationBackground(ctx, id)
		if err != nil || !bg {
			t.Fatalf("%s background after reopen = %v, %v; want true, nil", id, bg, err)
		}
		v, err := s.ConversationView(ctx, id)
		if err != nil || !v.Background || v.BackgroundSinceNS <= 0 {
			t.Fatalf("ConversationView(%s) = Background:%v Since:%d err:%v; want true, >0, nil", id, v.Background, v.BackgroundSinceNS, err)
		}
	}
	bgSet, err := s.BackgroundConversations(ctx)
	if err != nil || !bgSet["legacy-1"] || !bgSet["bg-1"] || len(bgSet) != 2 {
		t.Fatalf("BackgroundConversations = %v, %v", bgSet, err)
	}
	views, err := s.ConversationViews(ctx)
	if err != nil {
		t.Fatalf("ConversationViews: %v", err)
	}
	for _, v := range views {
		if !v.Background {
			t.Fatalf("ConversationViews(%s).Background = false; want true", v.ID)
		}
	}

	if err := s.SetConversationBackground(ctx, "bg-1", false); err != nil {
		t.Fatalf("SetConversationBackground false: %v", err)
	}
	bg, err = s.ConversationBackground(ctx, "bg-1")
	if err != nil || bg {
		t.Fatalf("bg-1 after opt-out = %v, %v; want false, nil", bg, err)
	}
	v1, err := s.ConversationView(ctx, "bg-1")
	if err != nil || v1.BackgroundClearedNS <= 0 {
		t.Fatalf("bg-1 after opt-out BackgroundClearedNS = %d, %v; want >0", v1.BackgroundClearedNS, err)
	}
	// Redundant opt-out must not advance background_cleared_ns.
	if err := s.SetConversationBackground(ctx, "bg-1", false); err != nil {
		t.Fatalf("redundant SetConversationBackground false: %v", err)
	}
	v2, err := s.ConversationView(ctx, "bg-1")
	if err != nil || v2.BackgroundClearedNS != v1.BackgroundClearedNS {
		t.Fatalf("redundant opt-out changed BackgroundClearedNS: %d -> %d", v1.BackgroundClearedNS, v2.BackgroundClearedNS)
	}
}
