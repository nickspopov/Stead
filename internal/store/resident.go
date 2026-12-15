package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// resident holds at most one row: the conversation of the store's Resident.
// The default foreign key action refuses to delete that conversation.
const residentSchema = `CREATE TABLE IF NOT EXISTS resident (
    singleton INTEGER PRIMARY KEY NOT NULL CHECK(singleton=1),
    conversation_id TEXT NOT NULL UNIQUE REFERENCES conversations(id)
);`

func ensureResident(tx *sql.Tx) error {
	_, err := tx.Exec(residentSchema)
	return err
}

// CreateResident creates the store's Resident conversation together with its
// identity in one transaction. When a Resident already exists it creates
// nothing and returns an error wrapping ErrInvalidState.
func (s *Store) CreateResident(ctx context.Context) (string, error) {
	id, err := newID()
	if err != nil {
		return "", fmt.Errorf("resident ID: %w", err)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("create resident: %w", err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id) VALUES (?)", id); err != nil {
		return "", fmt.Errorf("create resident: %w", err)
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO resident(singleton,conversation_id) VALUES (1,?) ON CONFLICT(singleton) DO NOTHING", id)
	if err != nil {
		return "", fmt.Errorf("create resident: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", fmt.Errorf("create resident: %w", err)
	} else if n == 0 {
		return "", fmt.Errorf("create resident: resident already exists: %w", ErrInvalidState)
	}
	if err = tx.Commit(); err != nil {
		return "", fmt.Errorf("create resident: %w", err)
	}
	return id, nil
}

// ResidentID returns the Resident conversation, or ErrNotFound when the store
// has none. It never creates one.
func (s *Store) ResidentID(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT conversation_id FROM resident WHERE singleton=1").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resident: %w", err)
	}
	return id, nil
}

func (s *Store) IsResident(ctx context.Context, id string) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=?)", id).Scan(&exists); err != nil {
		return false, fmt.Errorf("resident: %w", err)
	}
	return exists, nil
}
