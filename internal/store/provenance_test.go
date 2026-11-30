package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// preProvenanceSchema is the messages table before provenance columns.
const preProvenanceSchema = `
CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL);
CREATE TABLE messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    role TEXT NOT NULL CHECK(role IN ('user','assistant','tool')),
    text TEXT NOT NULL,
    tool_call_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    arguments TEXT NOT NULL,
    provider_data TEXT,
    images TEXT
);
INSERT INTO conversations(id) VALUES ('legacy');
INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments) VALUES
    ('legacy','user','old question','','',''),
    ('legacy','assistant','old answer','','','');`

func TestProvenanceMigratesLegacyStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(preProvenanceSchema); err != nil {
		t.Fatal(err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, _, err := s.MessagesAfter(ctx, "legacy", 0, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("legacy rows = %d", len(page))
	}
	for _, m := range page {
		if m.Source != nil || m.CreatedNS != 0 || m.RunID != "" {
			t.Fatalf("legacy row gained provenance: %+v", m)
		}
	}
	var source string
	var created, run sql.NullString
	if err = s.db.QueryRow("SELECT source,created_ns,run_id FROM messages WHERE id=1").Scan(&source, &created, &run); err != nil {
		t.Fatal(err)
	}
	if source != "" || created.Valid || run.Valid {
		t.Fatalf("legacy columns = %q %v %v", source, created, run)
	}

	before := time.Now().UnixNano()
	ids, err := s.AppendBatch(ctx, "legacy", []Message{
		{Role: "user", Text: "done", Source: Source{Kind: "subagent", ID: "c1", Name: "worker", Status: "completed", Update: true}, RunID: "r1"},
		{Role: "assistant", Text: "noted", Source: Source{Kind: "assistant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, _, err = s.MessagesAfter(ctx, "legacy", 2, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || len(page) != 2 || ids[0] != page[0].ID || ids[1] != page[1].ID {
		t.Fatalf("ids %v, page %+v", ids, page)
	}
	want := Source{Kind: "subagent", ID: "c1", Name: "worker", Status: "completed", Update: true}
	if page[0].Source == nil || *page[0].Source != want || page[0].RunID != "r1" {
		t.Fatalf("first row provenance = %+v", page[0])
	}
	if page[1].Source == nil || page[1].Source.Kind != "assistant" || page[1].RunID != "" {
		t.Fatalf("second row provenance = %+v", page[1])
	}
	for _, m := range page {
		if m.CreatedNS < before || m.CreatedNS > time.Now().UnixNano() || time.Duration(m.CreatedNS-before) > time.Second {
			t.Fatalf("created_ns %d not within 1s of %d", m.CreatedNS, before)
		}
	}
}

func TestRunRowsCarryRunID(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := Source{Kind: "owner", Via: "local"}
	run, startID, err := s.StartRunMessage(ctx, id, Message{Role: "user", Text: "hi", Source: owner}, "local:1")
	if err != nil {
		t.Fatal(err)
	}
	steerID, err := s.AppendRunMessage(ctx, run, "local:2", Message{Role: "user", Text: "steer", Source: owner})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.AppendRunMessage(ctx, run, "local:2", Message{Role: "user", Text: "steer", Source: owner}); err != nil || again != 0 {
		t.Fatalf("duplicate steering = %d, %v; want 0, nil", again, err)
	}
	finalID, err := s.FinishRunMessage(ctx, run, "completed", &Message{Role: "assistant", Text: "ok", Source: Source{Kind: "assistant"}})
	if err != nil {
		t.Fatal(err)
	}
	page, _, err := s.MessagesAfter(ctx, id, 0, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) == 3 && (page[0].ID != startID || page[1].ID != steerID || page[2].ID != finalID) {
		t.Fatalf("returned ids %d,%d,%d; stored %d,%d,%d", startID, steerID, finalID, page[0].ID, page[1].ID, page[2].ID)
	}
	if len(page) != 3 {
		t.Fatalf("rows = %d", len(page))
	}
	for i, m := range page {
		if m.RunID != run || m.Source == nil || m.CreatedNS == 0 {
			t.Fatalf("row %d = %+v", i, m)
		}
	}
	if *page[0].Source != owner || *page[1].Source != owner || page[2].Source.Kind != "assistant" {
		t.Fatalf("sources = %+v %+v %+v", page[0].Source, page[1].Source, page[2].Source)
	}
}
