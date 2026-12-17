package store

import (
	"context"
	"encoding/json"
	"fmt"
)

// UpdateResidentSettings replaces the settings of Resident id with next, only
// while it is On at epoch and its stored settings still decode to expected.
// Stored JSON written before a field existed decodes with that field zero, as
// in Resident. FoldTokens changes only while FoldTargetTokens is 0 before and
// after the edit. A Resident that left that state or whose settings changed
// meanwhile is left unchanged and the error wraps ErrInvalidState.
func (s *Store) UpdateResidentSettings(ctx context.Context, id string, epoch int64, expected, next ResidentSettings) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if err := expected.ValidateFoldEdit(next); err != nil {
		return err
	}
	encoded, target, err := encodeResidentSettings(next)
	if err != nil {
		return err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	defer tx.Rollback()
	// The first statement writes, so the transaction holds the write lock before
	// it reads and another handle cannot interleave.
	claimed, err := tx.ExecContext(ctx, "UPDATE resident SET settings=settings WHERE conversation_id=?", id)
	if err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	if n, err := claimed.RowsAffected(); err != nil {
		return fmt.Errorf("resident settings: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	var mode, raw string
	var current int64
	var storedTarget int
	if err = tx.QueryRowContext(ctx, "SELECT mode,epoch,settings,fold_target_tokens FROM resident WHERE conversation_id=?", id).Scan(&mode, &current, &raw, &storedTarget); err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	var stored ResidentSettings
	if err = json.Unmarshal([]byte(raw), &stored); err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	stored.FoldTargetTokens = storedTarget
	if mode != ResidentOn || current != epoch || stored != expected {
		return fmt.Errorf("resident settings: not On at epoch %d or changed meanwhile: %w", epoch, ErrInvalidState)
	}
	result, err := tx.ExecContext(ctx, "UPDATE resident SET settings=?,fold_target_tokens=? WHERE conversation_id=? AND mode=? AND epoch=? AND settings=? AND fold_target_tokens=?",
		encoded, target, id, ResidentOn, epoch, raw, storedTarget)
	if err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("resident settings: %w", err)
	} else if n != 1 {
		return fmt.Errorf("resident settings: changed meanwhile: %w", ErrInvalidState)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("resident settings: %w", err)
	}
	return nil
}

// ValidateFoldEdit applies the same size-mode restrictions to previews and writes.
func (prior ResidentSettings) ValidateFoldEdit(next ResidentSettings) error {
	bytes, target := prior.FoldTokens != next.FoldTokens, prior.FoldTargetTokens != next.FoldTargetTokens
	switch {
	case bytes && target:
		return fmt.Errorf("resident settings: change foldTokens or foldTargetTokens, not both at once: %w", ErrInvalidState)
	case bytes && next.FoldTargetTokens > 0:
		return fmt.Errorf("resident settings: foldTokens is unused while foldTargetTokens is %d; set foldTargetTokens to 0 first: %w", next.FoldTargetTokens, ErrInvalidState)
	}
	return nil
}
