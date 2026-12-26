package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	OwnerInstructionsKey      = "owner/instructions"
	MaxOwnerInstructionsRunes = 8000
)

var (
	ErrOwnerInstructionsConflict   = errors.New("owner instructions changed meanwhile")
	ErrOwnerInstructionsUnreadable = errors.New("owner instructions are unreadable")
)

type ownerInstructionsRecord struct {
	Text string `json:"text"`
}

func normalizeOwnerInstructions(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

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

func encodeOwnerInstructions(text string) ([]byte, error) {
	return json.Marshal(ownerInstructionsRecord{Text: text})
}

func decodeOwnerInstructions(raw []byte) (string, error) {
	var rec ownerInstructionsRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", fmt.Errorf("%w: %v", ErrOwnerInstructionsUnreadable, err)
	}
	if err := ValidateOwnerInstructions(rec.Text); err != nil {
		return "", fmt.Errorf("%w: %v", ErrOwnerInstructionsUnreadable, err)
	}
	if rec.Text != normalizeOwnerInstructions(rec.Text) {
		return "", fmt.Errorf("%w: non-canonical text", ErrOwnerInstructionsUnreadable)
	}
	canonical, err := encodeOwnerInstructions(rec.Text)
	if err != nil || !bytes.Equal(raw, canonical) {
		return "", ErrOwnerInstructionsUnreadable
	}
	return rec.Text, nil
}

// OwnerInstructions returns the stored owner instructions text, or "" when absent.
func (s *Store) OwnerInstructions(ctx context.Context) (string, error) {
	raw, err := s.GetState(ctx, OwnerInstructionsKey)
	if err != nil || raw == nil {
		return "", err
	}
	return decodeOwnerInstructions(raw)
}

// SetOwnerInstructions saves text in one transaction. When base is non-nil, the
// stored text (absent = "") must equal *base. When base is nil, the stored row
// must be damaged; otherwise it refuses with ErrOwnerInstructionsConflict.
func (s *Store) SetOwnerInstructions(ctx context.Context, base *string, text string) (string, error) {
	if err := ValidateOwnerInstructions(text); err != nil {
		return "", err
	}
	text = normalizeOwnerInstructions(text)
	canonical, err := encodeOwnerInstructions(text)
	if err != nil {
		return "", fmt.Errorf("owner instructions: %w", err)
	}

	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("owner instructions: %w", err)
	}
	defer tx.Rollback()

	var value string
	var stored string
	var damaged bool
	err = tx.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", OwnerInstructionsKey).Scan(&value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return "", fmt.Errorf("owner instructions: %w", err)
	default:
		var decErr error
		stored, decErr = decodeOwnerInstructions([]byte(value))
		damaged = decErr != nil
	}

	if base == nil {
		if !damaged {
			return "", fmt.Errorf("%w (record is not damaged)", ErrOwnerInstructionsConflict)
		}
	} else {
		if damaged {
			return "", ErrOwnerInstructionsUnreadable
		}
		if stored != *base {
			return "", ErrOwnerInstructionsConflict
		}
	}

	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, OwnerInstructionsKey, string(canonical)); err != nil {
		return "", fmt.Errorf("owner instructions: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return "", fmt.Errorf("owner instructions: %w", err)
	}
	return text, nil
}
