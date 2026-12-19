package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func validConversationState(id, key string, value json.RawMessage) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("store: empty conversation ID")
	}
	if key == "" {
		return errors.New("store: empty state key")
	}
	if !json.Valid(value) {
		return errors.New("store: state value is not valid JSON")
	}
	return nil
}

// CreateConversationWithState publishes a caller-supplied conversation ID and
// its catalog entry atomically. The catalog remains the managed root's authority;
// this method deliberately creates no model/kernel sidecar state.
func (s *Store) CreateConversationWithState(ctx context.Context, id, key string, value json.RawMessage) error {
	if err := validConversationState(id, key, value); err != nil {
		return err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id) VALUES (?)", id); err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	return nil
}

// ErrResidentNotOn refuses catalog changes to a Resident in Stopping or Off.
var ErrResidentNotOn = errors.New("store: resident is not on")

// PutSessionState writes the catalog state for a change to root id. When id is
// the Resident it writes only while the Resident is On, in the same
// transaction as the check, so it cannot interleave with TransitionResident.
func (s *Store) PutSessionState(ctx context.Context, id, key string, value json.RawMessage) error {
	if err := validConversationState(id, key, value); err != nil {
		return err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("put session state: %w", err)
	}
	defer tx.Rollback()
	var mode string
	err = tx.QueryRowContext(ctx, "SELECT mode FROM resident WHERE conversation_id=?", id).Scan(&mode)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("put session state: %w", err)
	}
	if err == nil && mode != ResidentOn {
		return fmt.Errorf("resident %s: %w", mode, ErrResidentNotOn)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
		return fmt.Errorf("put session state: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("put session state: %w", err)
	}
	return nil
}

// DeleteConversationWithState purges one quiescent conversation and publishes
// the catalog tombstone in the same transaction. The host must first prevent
// admission and cancel/wait for active work; this method never discards a live run.
// Global memory, harness state, and other conversations are not touched.
func (s *Store) DeleteConversationWithState(ctx context.Context, id, key string, value json.RawMessage) error {
	if err := validConversationState(id, key, value); err != nil {
		return err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete conversation with state: %w", err)
	}
	defer tx.Rollback()
	if err = purgeConversation(ctx, tx, id, key); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
		return fmt.Errorf("publish conversation tombstone: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("delete conversation with state: %w", err)
	}
	return nil
}

// PurgeConversation atomically removes one quiescent conversation and its
// operational state without publishing or changing any session catalog. The host
// must fence new admissions and cancel/wait for execution before calling it.
func (s *Store) PurgeConversation(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("store: empty conversation ID")
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("purge conversation: %w", err)
	}
	defer tx.Rollback()
	if err = purgeConversation(ctx, tx, id, ""); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("purge conversation: %w", err)
	}
	return nil
}

func purgeConversation(ctx context.Context, tx *sql.Tx, id, protectedKey string) error {
	var err error
	if err = conversationExists(ctx, tx, id); err != nil {
		return err
	}
	var running int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM runs WHERE conversation_id=? AND status='running'", id).Scan(&running); err != nil {
		return err
	}
	if running != 0 {
		return fmt.Errorf("conversation %q has active runs: %w", id, ErrInvalidState)
	}
	statements := []string{
		"DELETE FROM run_inputs WHERE run_id IN (SELECT id FROM runs WHERE conversation_id=?)",
		"DELETE FROM run_events WHERE conversation_id=?",
		"DELETE FROM runs WHERE conversation_id=?",
		"DELETE FROM summaries WHERE conversation_id=?",
		"DELETE FROM voice_chunks WHERE conversation_id=?",
		"DELETE FROM messages WHERE conversation_id=?",
		"DELETE FROM conversations WHERE id=?",
	}
	for _, statement := range statements {
		if _, err = tx.ExecContext(ctx, statement, id); err != nil {
			return fmt.Errorf("purge conversation: %w", err)
		}
	}
	operationKeys, err := conversationOperationKeys(ctx, tx, id)
	if err != nil {
		return fmt.Errorf("inspect conversation operations: %w", err)
	}
	for _, operationKey := range operationKeys {
		if operationKey == protectedKey {
			return errors.New("store: catalog key conflicts with operation receipt")
		}
		tombstone, _ := json.Marshal(struct {
			SessionID string `json:"session_id"`
			Status    string `json:"status"`
		}{id, "deleted"})
		if _, err = tx.ExecContext(ctx, "UPDATE state SET value=? WHERE key=?", string(tombstone), operationKey); err != nil {
			return fmt.Errorf("purge operation result: %w", err)
		}
	}
	for _, stateKey := range conversationStateKeys(id) {
		if stateKey == protectedKey {
			return errors.New("store: catalog key conflicts with conversation state")
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM state WHERE key=?", stateKey); err != nil {
			return fmt.Errorf("purge conversation state: %w", err)
		}
	}
	return nil
}

// Operation receipt keys hash a task key, not its session. Sanitize only receipts
// whose explicit owner matches; ownerless legacy receipts cannot be attributed.
// Minimal deleted receipts preserve the no-replay fence without retaining results.
func conversationOperationKeys(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	const prefix = "continual/v1/operation/"
	rows, err := tx.QueryContext(ctx, "SELECT key,value FROM state WHERE substr(key,1,?)=?", len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		var owner struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(value, &owner); err != nil {
			return nil, fmt.Errorf("invalid operation receipt %s: %w", key, err)
		}
		if owner.SessionID == id {
			keys = append(keys, key)
		}
	}
	return keys, rows.Err()
}

func conversationStateKeys(id string) []string {
	sum := sha256.Sum256([]byte(id))
	hashed := hex.EncodeToString(sum[:])
	return []string{
		"model/" + id, "cache-retention/" + id, "kernel/" + id, "notes/" + id, "process-generation/" + id,
		"context:notes:" + id, "context:summary:" + id, "context:manifest:" + id, "context:projection:" + id, "context:pending:" + id, "context:compaction:" + id, "context:memory-cursor:" + id,
		"reflection:cursor:" + id, "reflection:child:" + id, "harness/v1/session/" + hashed, "continual/v1/goal/" + hashed,
	}
}
