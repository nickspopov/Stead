package slack

import (
	"context"
	"errors"
	"fmt"
)

// Enqueue stores a proactive delivery to the conversation's immutable canonical anchor.
// dedupKey identifies one logical output across producer restarts. It must not contain secrets.
func (s *Service) Enqueue(ctx context.Context, conversationID, text, dedupKey string) error {
	if dedupKey == "" {
		return errors.New("proactive delivery requires a stable dedup key")
	}
	var channel, thread string
	if err := s.ledger.db.QueryRowContext(ctx, `SELECT channel,thread FROM routes WHERE conversation=? AND reply_only=0 ORDER BY rowid LIMIT 1`, conversationID).Scan(&channel, &thread); err != nil {
		return err
	}
	s.ledger.mu.Lock()
	defer s.ledger.mu.Unlock()
	tx, err := s.ledger.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for part, chunk := range splitText(text) {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO outbox(id,channel,thread,text,dedup_key) VALUES(?,?,?,?,?)`, newID(), channel, thread, chunk, fmt.Sprintf("%s/%s/%d", conversationID, dedupKey, part))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
