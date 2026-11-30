package store

import (
	"context"
	"database/sql"
	"errors"
)

// LatestRun selects the most recently admitted run, not a lexicographic UUID.
func (s *Store) LatestRun(ctx context.Context, id string) (runID, status string, err error) {
	if err = conversationExists(ctx, s.db, id); err != nil {
		return "", "", err
	}
	err = s.db.QueryRowContext(ctx, `SELECT id,status FROM runs WHERE conversation_id=? ORDER BY rowid DESC LIMIT 1`, id).Scan(&runID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return
}
func (s *Store) RunStatus(ctx context.Context, id string) (status string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT status FROM runs WHERE id=?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "unknown", nil
	}
	return
}
