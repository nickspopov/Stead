package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CLISession is the native session a CLI provider (claude-cli, agy) keeps for
// one conversation. It is a cache: Stead history stays authoritative, and the
// provider resumes the session only while SeenCount rows hashing to SeenHash
// are a prefix of that history. Fingerprint identifies the session's file
// outside the Stead home as it was when its last process ended; it is empty
// while a process may still write it. The record names the session Stead
// owns: it outlives its conversation until the provider has removed that
// session's files (OrphanCLISessions). Dir is the canonical conversation
// dir of the Stead home that created the session; a record copied into
// another home is not that home's.
type CLISession struct {
	Conversation string
	Provider     string
	SessionID    string
	Dir          string
	SeenCount    int
	SeenHash     string
	Fingerprint  string
}

const cliSessionsSchema = `CREATE TABLE IF NOT EXISTS cli_sessions (
    conversation_id TEXT NOT NULL,
    provider TEXT NOT NULL,
    session_id TEXT NOT NULL,
    dir TEXT NOT NULL,
    seen_count INTEGER NOT NULL,
    seen_hash TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    PRIMARY KEY (conversation_id, provider)
);`

// CLISession returns the provider's native session record of the conversation, if any.
func (s *Store) CLISession(ctx context.Context, conversation, provider string) (CLISession, bool, error) {
	r := CLISession{Conversation: conversation, Provider: provider}
	err := s.db.QueryRowContext(ctx, `SELECT session_id,dir,seen_count,seen_hash,fingerprint FROM cli_sessions WHERE conversation_id=? AND provider=?`, conversation, provider).
		Scan(&r.SessionID, &r.Dir, &r.SeenCount, &r.SeenHash, &r.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return CLISession{}, false, nil
	}
	if err != nil {
		return CLISession{}, false, fmt.Errorf("read CLI session: %w", err)
	}
	return r, true, nil
}

// PutCLISession replaces the provider's native session record of the conversation.
func (s *Store) PutCLISession(ctx context.Context, r CLISession) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO cli_sessions(conversation_id,provider,session_id,dir,seen_count,seen_hash,fingerprint) VALUES (?,?,?,?,?,?,?)`,
		r.Conversation, r.Provider, r.SessionID, r.Dir, r.SeenCount, r.SeenHash, r.Fingerprint)
	if err != nil {
		return fmt.Errorf("write CLI session: %w", err)
	}
	return nil
}

func (s *Store) DeleteCLISession(ctx context.Context, conversation, provider string) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM cli_sessions WHERE conversation_id=? AND provider=?", conversation, provider); err != nil {
		return fmt.Errorf("delete CLI session: %w", err)
	}
	return nil
}

func (s *Store) ConversationExists(ctx context.Context, id string) (bool, error) {
	err := conversationExists(ctx, s.db, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// OrphanCLISessions lists the records whose conversation no longer exists.
func (s *Store) OrphanCLISessions(ctx context.Context) ([]CLISession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,provider,session_id,dir,seen_count,seen_hash,fingerprint FROM cli_sessions WHERE conversation_id NOT IN (SELECT id FROM conversations)`)
	if err != nil {
		return nil, fmt.Errorf("read CLI sessions: %w", err)
	}
	defer rows.Close()
	var out []CLISession
	for rows.Next() {
		var r CLISession
		if err = rows.Scan(&r.Conversation, &r.Provider, &r.SessionID, &r.Dir, &r.SeenCount, &r.SeenHash, &r.Fingerprint); err != nil {
			return nil, fmt.Errorf("read CLI sessions: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
