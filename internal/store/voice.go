package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The voice transcript is an owner-facing record of live voice calls. It is
// kept apart from messages: nothing here reaches the model context or recall.
const voiceSchema = `CREATE TABLE IF NOT EXISTS voice_chunks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    call_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    text TEXT NOT NULL,
    created_ns INTEGER NOT NULL,
    UNIQUE(conversation_id, call_id, seq)
);
CREATE INDEX IF NOT EXISTS voice_chunks_calls ON voice_chunks(conversation_id, seq, id);`

const (
	MaxVoiceChunkBytes = 16 << 10
	MaxVoiceCallBytes  = 256 << 10
	MaxVoicePageCalls  = 20
)

var (
	ErrVoiceInvalid = errors.New("store: invalid voice chunk")
	ErrVoiceFull    = errors.New("store: voice call transcript is full")
	voiceCallID     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// VoiceCall is one call's transcript: its chunks joined in seq order. Cursor
// is the row id of chunk 0; pages read calls with a smaller cursor.
type VoiceCall struct {
	ID        string
	Cursor    int64
	StartedNS int64
	Text      string
}

// AppendVoice stores chunk seq of call in conversation. Chunks start at 0 and
// arrive in order; a repeated chunk with the same text is a no-op and answers
// false, with other text it fails with ErrInvalidState, as does a gap.
func (s *Store) AppendVoice(ctx context.Context, conversation, call string, seq int, text string) (bool, error) {
	switch {
	case !voiceCallID.MatchString(call):
		return false, fmt.Errorf("%w: call id must match %s", ErrVoiceInvalid, voiceCallID)
	case seq < 0:
		return false, fmt.Errorf("%w: seq must not be negative", ErrVoiceInvalid)
	case text == "" || len(text) > MaxVoiceChunkBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0):
		return false, fmt.Errorf("%w: text must be 1..%d bytes of UTF-8 without NUL", ErrVoiceInvalid, MaxVoiceChunkBytes)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	defer tx.Rollback()
	if err = conversationExists(ctx, tx, conversation); err != nil {
		return false, err
	}
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT text FROM voice_chunks WHERE conversation_id=? AND call_id=? AND seq=?`, conversation, call, seq).Scan(&stored)
	switch {
	case err == nil && stored == text:
		return false, nil
	case err == nil:
		return false, fmt.Errorf("voice chunk %d of call %s holds other text: %w", seq, call, ErrInvalidState)
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("append voice: %w", err)
	}
	var chunks, size int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(length(CAST(text AS BLOB))),0) FROM voice_chunks WHERE conversation_id=? AND call_id=?`, conversation, call).Scan(&chunks, &size); err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	if seq != chunks {
		return false, fmt.Errorf("voice chunk %d of call %s, expected %d: %w", seq, call, chunks, ErrInvalidState)
	}
	if size+len(text) > MaxVoiceCallBytes {
		return false, fmt.Errorf("%w: at most %d bytes per call", ErrVoiceFull, MaxVoiceCallBytes)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO voice_chunks(conversation_id,call_id,seq,text,created_ns) VALUES (?,?,?,?,?)`, conversation, call, seq, text, time.Now().UnixNano()); err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	return true, nil
}

// VoiceCalls reads up to MaxVoicePageCalls calls of conversation, newest
// first, whose cursor is below before (0 reads from the newest). next is the
// cursor for the following page, 0 when no older call exists.
func (s *Store) VoiceCalls(ctx context.Context, conversation string, before int64) ([]VoiceCall, int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("voice calls: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,call_id,created_ns FROM voice_chunks
WHERE conversation_id=? AND seq=0 AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?`, conversation, before, before, MaxVoicePageCalls+1)
	if err != nil {
		return nil, 0, fmt.Errorf("voice calls: %w", err)
	}
	calls := []VoiceCall{}
	for rows.Next() {
		var call VoiceCall
		if err = rows.Scan(&call.Cursor, &call.ID, &call.StartedNS); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("voice calls: %w", err)
		}
		calls = append(calls, call)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, fmt.Errorf("voice calls: %w", err)
	}
	var next int64
	if len(calls) > MaxVoicePageCalls {
		calls = calls[:MaxVoicePageCalls]
		next = calls[MaxVoicePageCalls-1].Cursor
	}
	for i := range calls {
		if calls[i].Text, err = voiceText(ctx, tx, conversation, calls[i].ID); err != nil {
			return nil, 0, fmt.Errorf("voice calls: %w", err)
		}
	}
	return calls, next, nil
}

func voiceText(ctx context.Context, tx *sql.Tx, conversation, call string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT text FROM voice_chunks WHERE conversation_id=? AND call_id=? ORDER BY seq`, conversation, call)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var text strings.Builder
	for rows.Next() {
		var chunk string
		if err = rows.Scan(&chunk); err != nil {
			return "", err
		}
		text.WriteString(chunk)
	}
	return text.String(), rows.Err()
}
