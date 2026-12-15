package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	// ResidentRoutingBackupKey holds the ResidentRoutingBackup of the last Off
	// that had Slack routing to back up.
	ResidentRoutingBackupKey = "resident/routing-backup"
	// ResidentRoutingNotedKey holds the epoch of the last backup shown to the
	// Resident; it is written with the step that showed it.
	ResidentRoutingNotedKey = "resident/routing-noted"
)

// ResidentRoutingBackup points to the backup of the Resident Slack routing
// flags written when it stopped at Epoch.
type ResidentRoutingBackup struct {
	Conversation string `json:"conversation"`
	Epoch        int64  `json:"epoch"`
	Path         string `json:"path"`
}

// BeginResidentStop moves Resident id from On at epoch to Stopping and clears
// its Slack routing flags, which must still equal slack. A non-nil backup
// becomes the last useful backup in the same transaction. Other settings are
// kept as stored. A Resident that left (On, epoch) or whose flags changed is
// left unchanged and the error wraps ErrInvalidState.
func (s *Store) BeginResidentStop(ctx context.Context, id string, epoch int64, slack ResidentSlack, backup *ResidentRoutingBackup) error {
	var pointer []byte
	if backup != nil {
		var err error
		if pointer, err = json.Marshal(backup); err != nil {
			return err
		}
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	defer tx.Rollback()
	// The first statement writes, so the transaction holds the write lock before
	// it reads and another handle cannot interleave.
	claimed, err := tx.ExecContext(ctx, "UPDATE resident SET settings=settings WHERE conversation_id=?", id)
	if err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	if n, err := claimed.RowsAffected(); err != nil {
		return fmt.Errorf("resident stop: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	var mode, raw string
	var current int64
	if err = tx.QueryRowContext(ctx, "SELECT mode,epoch,settings FROM resident WHERE conversation_id=?", id).Scan(&mode, &current, &raw); err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	if mode != ResidentOn || current != epoch {
		return fmt.Errorf("resident transition on to stopping at epoch %d: stale state: %w", epoch, ErrInvalidState)
	}
	var settings ResidentSettings
	if err = json.Unmarshal([]byte(raw), &settings); err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	if settings.Slack != slack {
		return fmt.Errorf("resident stop: Slack routing changed meanwhile: %w", ErrInvalidState)
	}
	settings.Slack = ResidentSlack{}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE resident SET mode=?,settings=? WHERE conversation_id=?", ResidentStopping, string(encoded), id); err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	if pointer != nil {
		if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, ResidentRoutingBackupKey, string(pointer)); err != nil {
			return fmt.Errorf("resident stop: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("resident stop: %w", err)
	}
	return nil
}

// ResidentRoutingBackup returns the last useful backup and the epoch of the
// last backup shown, 0 for none, or ErrNotFound when there is no backup.
func (s *Store) ResidentRoutingBackup(ctx context.Context) (ResidentRoutingBackup, int64, error) {
	var backup ResidentRoutingBackup
	var raw string
	var noted int64
	err := s.db.QueryRowContext(ctx, `SELECT b.value, COALESCE((SELECT value FROM state WHERE key=?),'0') FROM state b WHERE b.key=?`,
		ResidentRoutingNotedKey, ResidentRoutingBackupKey).Scan(&raw, &noted)
	if errors.Is(err, sql.ErrNoRows) {
		return backup, 0, ErrNotFound
	}
	if err != nil {
		return backup, 0, fmt.Errorf("resident routing backup: %w", err)
	}
	if err = json.Unmarshal([]byte(raw), &backup); err != nil {
		return backup, 0, fmt.Errorf("resident routing backup: %w", err)
	}
	return backup, noted, nil
}
