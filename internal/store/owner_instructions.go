package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// OwnerInstructionsKey is the state key holding the owner's instructions
	// for an agent home. Older releases ignore unknown keys in state.
	OwnerInstructionsKey = "owner/instructions"

	// MaxOwnerInstructionsRunes is the maximum length of owner instructions in runes.
	MaxOwnerInstructionsRunes = 8000
)

var (
	// ErrOwnerInstructionsConflict reports a save against a stale revision.
	ErrOwnerInstructionsConflict = errors.New("owner instructions changed meanwhile")

	// ErrOwnerInstructionsUnreadable reports a damaged owner/instructions record.
	ErrOwnerInstructionsUnreadable = errors.New("owner instructions are unreadable")
)

// OwnerInstructions is the stored owner/instructions state record.
type OwnerInstructions struct {
	Text     string `json:"text"`
	Revision int64  `json:"revision"`
}

// ValidateOwnerInstructions checks the owner instructions text constraints:
// valid UTF-8, no NUL bytes, at most MaxOwnerInstructionsRunes runes.
func ValidateOwnerInstructions(text string) error {
	if !utf8.ValidString(text) {
		return fmt.Errorf("owner instructions must be valid UTF-8: %w", ErrInvalidState)
	}
	if strings.ContainsRune(text, 0) {
		return fmt.Errorf("owner instructions must not contain NUL: %w", ErrInvalidState)
	}
	if utf8.RuneCountInString(text) > MaxOwnerInstructionsRunes {
		return fmt.Errorf("owner instructions must be at most %d characters: %w", MaxOwnerInstructionsRunes, ErrInvalidState)
	}
	return nil
}

func decodeOwnerInstructions(raw []byte) (OwnerInstructions, error) {
	if len(raw) == 0 {
		return OwnerInstructions{}, nil
	}
	var out *OwnerInstructions
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return OwnerInstructions{}, fmt.Errorf("%w: %v", ErrOwnerInstructionsUnreadable, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return OwnerInstructions{}, fmt.Errorf("%w: trailing data", ErrOwnerInstructionsUnreadable)
	}
	if out == nil || out.Revision < 0 {
		return OwnerInstructions{}, fmt.Errorf("%w: invalid record", ErrOwnerInstructionsUnreadable)
	}
	if err := ValidateOwnerInstructions(out.Text); err != nil {
		return OwnerInstructions{}, fmt.Errorf("%w: %v", ErrOwnerInstructionsUnreadable, err)
	}
	return *out, nil
}

// OwnerInstructions returns the stored owner instructions for this home, or
// an empty text at revision 0 when no record exists yet.
func (s *Store) OwnerInstructions(ctx context.Context) (OwnerInstructions, error) {
	raw, err := s.GetState(ctx, OwnerInstructionsKey)
	if err != nil {
		return OwnerInstructions{}, err
	}
	if raw == nil {
		return OwnerInstructions{}, nil
	}
	return decodeOwnerInstructions(raw)
}

// SetOwnerInstructions atomically saves text when the stored revision equals
// expectedRevision, advancing the revision by one.
func (s *Store) SetOwnerInstructions(ctx context.Context, expectedRevision int64, text string) (OwnerInstructions, error) {
	if err := ValidateOwnerInstructions(text); err != nil {
		return OwnerInstructions{}, err
	}
	if expectedRevision < 0 {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: negative revision: %w", ErrInvalidState)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	defer tx.Rollback()

	var current OwnerInstructions
	var value string
	err = tx.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", OwnerInstructionsKey).Scan(&value)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if err == nil {
		current, err = decodeOwnerInstructions([]byte(value))
		if err != nil {
			return OwnerInstructions{}, err
		}
	}
	if current.Revision != expectedRevision {
		return OwnerInstructions{}, fmt.Errorf("%w (current %d, expected %d)", ErrOwnerInstructionsConflict, current.Revision, expectedRevision)
	}
	next := OwnerInstructions{Text: text, Revision: current.Revision + 1}
	encoded, err := json.Marshal(next)
	if err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, OwnerInstructionsKey, string(encoded)); err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	return next, nil
}

// ReplaceDamagedOwnerInstructions overwrites an unreadable owner/instructions
// record in the same transaction. It refuses with ErrOwnerInstructionsConflict
// when the record is absent or readable, so it can never bypass a conflict.
func (s *Store) ReplaceDamagedOwnerInstructions(ctx context.Context, text string) (OwnerInstructions, error) {
	if err := ValidateOwnerInstructions(text); err != nil {
		return OwnerInstructions{}, err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	defer tx.Rollback()

	var value string
	err = tx.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", OwnerInstructionsKey).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnerInstructions{}, fmt.Errorf("%w (record is not damaged)", ErrOwnerInstructionsConflict)
	}
	if err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if _, decErr := decodeOwnerInstructions([]byte(value)); decErr == nil {
		return OwnerInstructions{}, fmt.Errorf("%w (record is not damaged)", ErrOwnerInstructionsConflict)
	}
	next := OwnerInstructions{Text: text, Revision: 1}
	encoded, err := json.Marshal(next)
	if err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, OwnerInstructionsKey, string(encoded)); err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return OwnerInstructions{}, fmt.Errorf("owner instructions: %w", err)
	}
	return next, nil
}
