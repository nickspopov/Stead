package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// SummaryRecord is one summary of a conversation's history FromID..ThroughID.
// Records are append-only. Level 0 is a cumulative compaction summary that
// covers the conversation from its start and updates PreviousID. Level 1 is a
// Resident fold of one closed segment; level n > 1 merges consecutive level
// n-1 records. A start has at most one record per level.
type SummaryRecord struct {
	ID             int64  `json:"id"`
	ConversationID string `json:"conversation_id"`
	FromID         int64  `json:"from_id"`
	ThroughID      int64  `json:"through_id"`
	PreviousID     int64  `json:"previous_id,omitempty"`
	Text           string `json:"text"`
	Model          string `json:"model,omitempty"`
	CreatedNS      int64  `json:"created_ns"`
	Level          int    `json:"level,omitempty"`
}

const summariesSchema = `CREATE TABLE IF NOT EXISTS summaries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    from_id INTEGER NOT NULL,
    through_id INTEGER NOT NULL,
    previous_id INTEGER REFERENCES summaries(id),
    text TEXT NOT NULL,
    model TEXT NOT NULL,
    created_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS summaries_conversation ON summaries(conversation_id, id);`

// ensureSummaries creates the table, adds level to stores created before
// folds (their records read as level 0) and replaces the level 1 start index
// of earlier builds with one per level.
func ensureSummaries(tx *sql.Tx) error {
	if _, err := tx.Exec(summariesSchema); err != nil {
		return err
	}
	columns, err := tableColumns(tx, "summaries")
	if err != nil {
		return err
	}
	if !columns["level"] {
		if _, err = tx.Exec("ALTER TABLE summaries ADD COLUMN level INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DROP INDEX IF EXISTS summaries_fold;
CREATE UNIQUE INDEX IF NOT EXISTS summaries_tier ON summaries(conversation_id, level, from_id) WHERE level>=1;`)
	return err
}

// AddSummary inserts a level 0 record r and, in the same transaction, the
// state values that states builds from the new record ID (the projection
// pointing to it). Resident records go through AddFold.
func (s *Store) AddSummary(ctx context.Context, r SummaryRecord, states func(id int64) (map[string]json.RawMessage, error)) (int64, error) {
	if r.ConversationID == "" || r.FromID <= 0 || r.ThroughID < r.FromID || r.Text == "" || r.CreatedNS <= 0 || r.Level != 0 {
		return 0, errors.New("store: invalid summary record")
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("add summary: %w", err)
	}
	defer tx.Rollback()
	var previous any
	if r.PreviousID != 0 {
		previous = r.PreviousID
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO summaries(conversation_id,from_id,through_id,previous_id,text,model,created_ns) VALUES(?,?,?,?,?,?,?)`, r.ConversationID, r.FromID, r.ThroughID, previous, r.Text, r.Model, r.CreatedNS)
	if err != nil {
		return 0, fmt.Errorf("add summary: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("add summary: %w", err)
	}
	if states != nil {
		values, err := states(id)
		if err != nil {
			return 0, err
		}
		if err = putStatesTx(ctx, tx, values); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("add summary: %w", err)
	}
	return id, nil
}

const summaryColumns = `id,conversation_id,from_id,through_id,COALESCE(previous_id,0),text,model,created_ns,level`

func scanSummary(row interface{ Scan(...any) error }) (SummaryRecord, error) {
	var r SummaryRecord
	err := row.Scan(&r.ID, &r.ConversationID, &r.FromID, &r.ThroughID, &r.PreviousID, &r.Text, &r.Model, &r.CreatedNS, &r.Level)
	return r, err
}

// Summary returns one record; a missing one is ErrNotFound.
func (s *Store) Summary(ctx context.Context, id int64) (SummaryRecord, error) {
	r, err := scanSummary(s.db.QueryRowContext(ctx, `SELECT `+summaryColumns+` FROM summaries WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SummaryRecord{}, fmt.Errorf("summary %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return SummaryRecord{}, fmt.Errorf("read summary: %w", err)
	}
	return r, nil
}

// SummaryView is a record as listed; a text longer than one page is cut,
// with TextOffset and Partial set, and continues on the next page.
type SummaryView struct {
	SummaryRecord
	// FromAt and ThroughAt are the source messages' times (UTC RFC3339),
	// null when unknown.
	FromAt     *string `json:"from_at"`
	ThroughAt  *string `json:"through_at"`
	TextBytes  int     `json:"text_bytes"`
	TextOffset int     `json:"text_offset,omitempty"`
	Partial    bool    `json:"partial,omitempty"`
}

// SummaryCursor continues a summaries page; pass its fields back unchanged.
type SummaryCursor struct {
	From   int64 `json:"from"`
	Offset int   `json:"offset,omitempty"`
}

// SummaryPage is part of a conversation's records, oldest first; Next is
// nil on the last page and always advances.
type SummaryPage struct {
	Summaries []SummaryView  `json:"summaries"`
	Next      *SummaryCursor `json:"next"`
}

// Summaries lists a conversation's records from the one with ID from (0:
// the first), starting at byte offset into its text, while the page's JSON
// fits maxBytes; a record larger than a page is cut on a character boundary.
func (s *Store) Summaries(ctx context.Context, conversationID string, from int64, offset, maxBytes int) (SummaryPage, error) {
	if err := validRecallBytes(maxBytes); err != nil {
		return SummaryPage{}, err
	}
	if offset < 0 {
		return SummaryPage{}, errors.New("store: offset must not be negative")
	}
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return SummaryPage{}, err
	}
	rows, err := s.db.QueryContext(ctx, summaryListing+` WHERE conversation_id=? AND id>=? ORDER BY id`, conversationID, from)
	if err != nil {
		return SummaryPage{}, fmt.Errorf("list summaries: %w", err)
	}
	defer rows.Close()
	page := SummaryPage{}
	page.Summaries, page.Next, err = pageSummaries(rows, offset, maxBytes, summaryEnvelope)
	return page, err
}
