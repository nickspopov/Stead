package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

// A store from before folds opens with its summaries read as level 0.
func TestSummariesLevelMigratesLegacyStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(`CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL);
CREATE TABLE summaries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    from_id INTEGER NOT NULL,
    through_id INTEGER NOT NULL,
    previous_id INTEGER REFERENCES summaries(id),
    text TEXT NOT NULL,
    model TEXT NOT NULL,
    created_ns INTEGER NOT NULL
);
INSERT INTO conversations(id) VALUES ('legacy');
INSERT INTO summaries(conversation_id,from_id,through_id,text,model,created_ns) VALUES ('legacy',1,4,'old','p/m',7);`); err != nil {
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
	want := SummaryRecord{ID: 1, ConversationID: "legacy", FromID: 1, ThroughID: 4, Text: "old", Model: "p/m", CreatedNS: 7}
	if got, err := s.Summary(ctx, 1); err != nil || got != want {
		t.Fatalf("legacy summary %+v %v", got, err)
	}
	if data, _ := json.Marshal(want); string(data) != `{"id":1,"conversation_id":"legacy","from_id":1,"through_id":4,"text":"old","model":"p/m","created_ns":7}` {
		t.Fatalf("level 0 JSON changed: %s", data)
	}
	if _, err = s.Fold(ctx, "legacy", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("level 0 read as fold: %v", err)
	}
}

func TestFoldsArePreparedOncePerSegmentOnlyForTheResident(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	ordinary := conversation(t, s)
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fold := SummaryRecord{ConversationID: resident, FromID: 3, ThroughID: 8, Text: "I agreed to the plan.", Model: "p/m", CreatedNS: 11, Level: 1}
	other := fold
	other.ConversationID = ordinary
	if _, err = s.AddSummary(ctx, other, nil); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("fold outside the Resident: %v", err)
	}
	other = fold
	other.Level = 2
	if _, err = s.AddSummary(ctx, other, nil); err == nil {
		t.Fatal("unknown level accepted")
	}
	if _, err = s.AddSummary(ctx, fold, func(int64) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"accepted": json.RawMessage(`{`)}, nil
	}); err == nil {
		t.Fatal("invalid state accepted")
	}
	if _, err = s.Fold(ctx, resident, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed fold was kept: %v", err)
	}
	id, err := s.AddSummary(ctx, fold, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddSummary(ctx, fold, nil); err == nil {
		t.Fatal("second fold of one segment start")
	}
	for range 2 {
		if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: ordinary, FromID: 3, ThroughID: 8, Text: "cumulative", CreatedNS: 1}, nil); err != nil {
			t.Fatalf("level 0 at a shared start: %v", err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	fold.ID = id
	if got, err := reopened.Fold(ctx, resident, 3); err != nil || got != fold {
		t.Fatalf("reopened fold %+v %v", got, err)
	}
	if _, err = reopened.Fold(ctx, resident, 4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fold at another start: %v", err)
	}
	if keys, err := reopened.StateKeys(ctx, "accepted"); err != nil || len(keys) != 0 {
		t.Fatalf("prepared fold wrote state: %v %v", keys, err)
	}
}
