package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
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
// its first state atomically: the catalog entry of a managed root, which stays
// its authority, or the model settings of a subagent. more are further states
// of the conversation; it writes no others.
func (s *Store) CreateConversationWithState(ctx context.Context, id, key string, value json.RawMessage, background bool, more map[string]json.RawMessage) error {
	states := map[string]json.RawMessage{key: value}
	maps.Copy(states, more)
	for key, value := range states {
		if err := validConversationState(id, key, value); err != nil {
			return err
		}
	}
	var bgSince any
	if background {
		bgSince = time.Now().UTC().UnixNano()
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id, background_since) VALUES (?, ?)", id, bgSince); err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	for key, value := range states {
		if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
			return fmt.Errorf("create conversation with state: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("create conversation with state: %w", err)
	}
	return nil
}

// ConversationBackground reports whether conversation id is opted into Background.
func (s *Store) ConversationBackground(ctx context.Context, id string) (bool, error) {
	var bg int
	err := s.db.QueryRowContext(ctx, "SELECT background_since IS NOT NULL FROM conversations WHERE id=?", id).Scan(&bg)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("conversation %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("read conversation background: %w", err)
	}
	return bg != 0, nil
}

// BackgroundConversations returns the set of conversation IDs currently marked Background.
func (s *Store) BackgroundConversations(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM conversations WHERE background_since IS NOT NULL")
	if err != nil {
		return nil, fmt.Errorf("list background conversations: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list background conversations: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SetConversationBackground sets or clears background_since for conversation id.
// Re-enabling preserves an existing background_since. Leaving Background counts
// as seeing what happened in it, except the outcome of a run still going; it also
// records background_cleared_ns, which clients that keep their own marks need.
func (s *Store) SetConversationBackground(ctx context.Context, id string, background bool) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	now := time.Now().UTC().UnixNano()
	var (
		res sql.Result
		err error
	)
	if background {
		res, err = s.db.ExecContext(ctx, "UPDATE conversations SET background_since=COALESCE(background_since, ?) WHERE id=?", now, id)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE conversations SET background_since=NULL,
    background_cleared_ns=CASE WHEN background_since IS NOT NULL THEN ? ELSE background_cleared_ns END,
    seen_message_id=CASE WHEN background_since IS NOT NULL THEN `+newestMessage+` ELSE seen_message_id END,
    seen_run_id=CASE WHEN background_since IS NOT NULL THEN COALESCE(`+newestEnded+`,seen_run_id) ELSE seen_run_id END
WHERE id=?`, now, id)
	}
	if err != nil {
		return fmt.Errorf("set conversation background: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set conversation background: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("conversation %q: %w", id, ErrNotFound)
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

// DiscardConversation purges a conversation nobody has used yet. One with a
// message or a run stays, with ErrInvalidState.
func (s *Store) DiscardConversation(ctx context.Context, id string) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("discard conversation: %w", err)
	}
	defer tx.Rollback()
	var used bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id=?) OR EXISTS(SELECT 1 FROM runs WHERE conversation_id=?)", id, id).Scan(&used); err != nil {
		return fmt.Errorf("discard conversation: %w", err)
	}
	if used {
		return fmt.Errorf("conversation %q is in use: %w", id, ErrInvalidState)
	}
	if err = purgeConversation(ctx, tx, id, ""); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("discard conversation: %w", err)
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
		"DELETE FROM reminders WHERE conversation_id=?",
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
		"model/" + id, "cache-retention/" + id, "native-tools/" + id, "kernel/" + id, "notes/" + id, "process-generation/" + id,
		"context:notes:" + id, "context:summary:" + id, "context:manifest:" + id, "context:projection:" + id, "context:media:" + id, "context:pending:" + id, "context:compaction:" + id, "context:memory-cursor:" + id,
		"reflection:cursor:" + id, "reflection:child:" + id, "harness/v1/session/" + hashed, "continual/v1/goal/" + hashed, "continual/v1/goal-view/" + hashed, "continual/v1/goal-wake/" + hashed,
	}
}
