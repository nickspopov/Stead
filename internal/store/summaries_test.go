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
	if _, err = s.FoldAt(ctx, "legacy", 1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("level 0 read as fold: %v", err)
	}
}

func TestAddSummaryWritesLevelZeroOnly(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	ordinary := conversation(t, s)
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{1, 2} {
		if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: resident, FromID: 3, ThroughID: 8, Text: "fold", CreatedNS: 1, Level: level}, nil); err == nil {
			t.Fatalf("level %d through AddSummary", level)
		}
	}
	for range 2 {
		if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: ordinary, FromID: 3, ThroughID: 8, Text: "cumulative", CreatedNS: 1}, nil); err != nil {
			t.Fatalf("level 0 at a shared start: %v", err)
		}
	}
	if _, err = s.FoldAt(ctx, resident, 1, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused fold was kept: %v", err)
	}
}

// A store of the first fold builds keeps its folds and gets one start
// index per level.
func TestSummariesFoldIndexMigratesOnce(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := s.AppendBatch(ctx, resident, []Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`DROP INDEX summaries_tier;
CREATE UNIQUE INDEX summaries_fold ON summaries(conversation_id, from_id) WHERE level=1;
INSERT INTO summaries(conversation_id,from_id,through_id,text,model,created_ns,level) VALUES (?,?,?,'old fold','p/m',5,1);`, resident, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		reopened, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var indexes []string
		rows, err := reopened.db.Query("SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='summaries' AND name LIKE 'summaries_%' ORDER BY name")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			indexes = append(indexes, name)
		}
		rows.Close()
		if len(indexes) != 2 || indexes[0] != "summaries_conversation" || indexes[1] != "summaries_tier" {
			t.Fatalf("indexes %v", indexes)
		}
		if got, err := reopened.FoldAt(ctx, resident, 1, ids[0]); err != nil || got.Text != "old fold" || got.Level != 1 {
			t.Fatalf("migrated fold %+v %v", got, err)
		}
		if err = reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
