package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// PutStates publishes related state values in one transaction, for example a
// context projection and its successful compaction receipt.
func (s *Store) PutStates(ctx context.Context, values map[string]json.RawMessage) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("write states: %w", err)
	}
	defer tx.Rollback()
	if err = putStatesTx(ctx, tx, values); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit states: %w", err)
	}
	return nil
}

func putStatesTx(ctx context.Context, tx *sql.Tx, values map[string]json.RawMessage) error {
	for key, value := range values {
		if key == "" {
			return errors.New("store: empty state key")
		}
		if !json.Valid(value) {
			return errors.New("store: state value is not valid JSON")
		}
	}
	for key, value := range values {
		if _, err := tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
			return fmt.Errorf("write states: %w", err)
		}
	}
	return nil
}

// StateKeys returns every state key that starts with prefix.
func (s *Store) StateKeys(ctx context.Context, prefix string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key FROM state WHERE substr(key,1,?)=? ORDER BY key`, len(prefix), prefix)
	if err != nil {
		return nil, fmt.Errorf("state keys: %w", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// DeleteStatePrefix removes every state key that starts with prefix and
// returns how many were removed.
func (s *Store) DeleteStatePrefix(ctx context.Context, prefix string) (int64, error) {
	if prefix == "" {
		return 0, errors.New("store: empty state key prefix")
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	result, err := s.db.ExecContext(ctx, `DELETE FROM state WHERE substr(key,1,?)=?`, len(prefix), prefix)
	if err != nil {
		return 0, fmt.Errorf("delete states: %w", err)
	}
	return result.RowsAffected()
}
