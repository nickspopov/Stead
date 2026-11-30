package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/input"
)

// A store with provenance columns but no files column opens with its rows intact
// and then records and reads owner files.
func TestFilesColumnMigratesProvenanceStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(preProvenanceSchema + `
ALTER TABLE messages ADD COLUMN source TEXT NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN created_ns INTEGER;
ALTER TABLE messages ADD COLUMN run_id TEXT;
INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments,images,created_ns) VALUES
    ('legacy','user','old image','','','','[{"mimeType":"image/png","data":"iVBORw0KGgo="}]',1);`); err != nil {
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
	if err != nil || len(page) != 3 || page[2].Text.Text != "old image" || page[2].Images != 1 || page[2].Files != nil {
		t.Fatalf("legacy rows %+v %v", page, err)
	}
	if _, err = s.MessageFile(ctx, "legacy", page[2].ID, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy file: %v", err)
	}
	files, _ := json.Marshal([]input.File{{Name: "a.pdf", MIME: "application/pdf", Bytes: 3, Path: "/x/1-a.pdf"}})
	ids, err := s.AppendBatch(ctx, "legacy", []Message{{Role: "user", Text: "new", Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.MessageFile(ctx, "legacy", ids[0], 0)
	if err != nil || got.Name != "a.pdf" || got.Path != "/x/1-a.pdf" {
		t.Fatalf("new file %+v %v", got, err)
	}
}
