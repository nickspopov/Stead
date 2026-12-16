package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The voice transcript is an owner-facing record of live voice calls. It is
// kept apart from messages: nothing here reaches the model context or recall.
// A chunk holds either text (calls stored before frames existed, frames NULL)
// or a JSON batch of frames (text empty) with the call's frame count and text
// bytes through that chunk, so an append reads only the last chunk.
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

func ensureVoiceSchema(tx *sql.Tx) error {
	if _, err := tx.Exec(voiceSchema); err != nil {
		return err
	}
	for _, column := range []string{"frames TEXT", "frame_total INTEGER", "text_total INTEGER"} {
		name, _, _ := strings.Cut(column, " ")
		var present int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('voice_chunks') WHERE name=?`, name).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := tx.Exec("ALTER TABLE voice_chunks ADD COLUMN " + column); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	MaxVoiceChunkBytes  = 16 << 10 // frame text of one batch
	MaxVoiceCallBytes   = 1 << 20  // frame text of one call
	MaxVoiceBatchFrames = 128
	MaxVoiceCallFrames  = 16384
	MaxVoicePageCalls   = 20
	// A page stops after the call that brings its stored transcript to this
	// size; with the call bounds a page stays below the 32 MiB a localclient
	// reads, even with JSON escaping of every text byte.
	MaxVoicePageBytes = 2 << 20
)

const (
	VoiceOwner      = "owner"
	VoiceAssistant  = "assistant"
	VoiceDelegation = "delegation"
)

var (
	ErrVoiceInvalid = errors.New("store: invalid voice chunk")
	ErrVoiceFull    = errors.New("store: voice call transcript is full")
	voiceCallID     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	voiceRequestID  = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
)

// VoiceFrame is one utterance of a call, or for VoiceDelegation the moment
// the owner's request RequestID was handed to the agent. Times are
// milliseconds from the start of the call.
type VoiceFrame struct {
	Speaker   string `json:"speaker"`
	StartMS   int64  `json:"start_ms"`
	EndMS     int64  `json:"end_ms"`
	Text      string `json:"text,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// VoiceCall is one call's transcript: Frames in seq order, or for a call
// stored before frames existed its Text chunks joined. Cursor is the row id
// of chunk 0; pages read calls with a smaller cursor.
type VoiceCall struct {
	ID        string
	Cursor    int64
	StartedNS int64
	Text      string
	Frames    []VoiceFrame
}

func validVoiceFrames(frames []VoiceFrame) error {
	if len(frames) == 0 || len(frames) > MaxVoiceBatchFrames {
		return fmt.Errorf("%w: a batch holds 1..%d frames", ErrVoiceInvalid, MaxVoiceBatchFrames)
	}
	size := 0
	for i, f := range frames {
		switch {
		case f.StartMS < 0 || f.EndMS < f.StartMS:
			return fmt.Errorf("%w: frame %d needs 0 <= start_ms <= end_ms", ErrVoiceInvalid, i)
		case f.Speaker == VoiceDelegation && (f.Text != "" || !voiceRequestID.MatchString(f.RequestID)):
			return fmt.Errorf("%w: delegation frame %d carries a request_id matching %s and no text", ErrVoiceInvalid, i, voiceRequestID)
		case f.Speaker == VoiceDelegation:
		case f.Speaker != VoiceOwner && f.Speaker != VoiceAssistant:
			return fmt.Errorf("%w: frame %d speaker must be owner, assistant or delegation", ErrVoiceInvalid, i)
		case f.RequestID != "" || f.Text == "" || !utf8.ValidString(f.Text) || strings.ContainsRune(f.Text, 0):
			return fmt.Errorf("%w: frame %d carries UTF-8 text without NUL and no request_id", ErrVoiceInvalid, i)
		}
		size += len(f.Text)
	}
	if size > MaxVoiceChunkBytes {
		return fmt.Errorf("%w: at most %d bytes of text per batch", ErrVoiceInvalid, MaxVoiceChunkBytes)
	}
	return nil
}

// AppendVoice stores frame batch seq of call in conversation. Batches start
// at 0 and arrive in order; a repeated batch with the same frames is a no-op
// and answers false, with other frames it fails with ErrInvalidState, as do a
// gap and a call stored before frames existed. epoch is the Resident epoch of
// the call, 0 for an ordinary conversation; a Resident accepts frames only
// while On at that epoch, checked in the writing transaction
// (ErrResidentNotOn).
func (s *Store) AppendVoice(ctx context.Context, conversation, call string, seq int, frames []VoiceFrame, epoch int64) (bool, error) {
	if !voiceCallID.MatchString(call) {
		return false, fmt.Errorf("%w: call id must match %s", ErrVoiceInvalid, voiceCallID)
	}
	if seq < 0 {
		return false, fmt.Errorf("%w: seq must not be negative", ErrVoiceInvalid)
	}
	if err := validVoiceFrames(frames); err != nil {
		return false, err
	}
	encoded, err := json.Marshal(frames)
	if err != nil {
		return false, fmt.Errorf("append voice: %w", err)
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
	var mode string
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT mode,epoch FROM resident WHERE conversation_id=?`, conversation).Scan(&mode, &current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if epoch != 0 {
			return false, fmt.Errorf("%w: epoch is only for the Resident", ErrVoiceInvalid)
		}
	case err != nil:
		return false, fmt.Errorf("append voice: %w", err)
	case mode != ResidentOn || current != epoch:
		return false, fmt.Errorf("resident voice transcript at epoch %d: %w", epoch, ErrResidentNotOn)
	}
	var last, frameTotal, textTotal int
	var lastFrames sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT seq,frames,COALESCE(frame_total,0),COALESCE(text_total,0) FROM voice_chunks
WHERE conversation_id=? AND call_id=? ORDER BY seq DESC LIMIT 1`, conversation, call).Scan(&last, &lastFrames, &frameTotal, &textTotal)
	chunks := last + 1
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chunks = 0
	case err != nil:
		return false, fmt.Errorf("append voice: %w", err)
	case !lastFrames.Valid:
		return false, fmt.Errorf("voice call %s holds a text transcript: %w", call, ErrInvalidState)
	}
	if seq < chunks {
		var stored string
		if err = tx.QueryRowContext(ctx, `SELECT frames FROM voice_chunks WHERE conversation_id=? AND call_id=? AND seq=?`, conversation, call, seq).Scan(&stored); err != nil {
			return false, fmt.Errorf("append voice: %w", err)
		}
		if stored != string(encoded) {
			return false, fmt.Errorf("voice batch %d of call %s holds other frames: %w", seq, call, ErrInvalidState)
		}
		return false, nil
	}
	if seq != chunks {
		return false, fmt.Errorf("voice batch %d of call %s, expected %d: %w", seq, call, chunks, ErrInvalidState)
	}
	frameTotal += len(frames)
	for _, f := range frames {
		textTotal += len(f.Text)
	}
	if textTotal > MaxVoiceCallBytes || frameTotal > MaxVoiceCallFrames {
		return false, fmt.Errorf("%w: at most %d bytes of text and %d frames per call", ErrVoiceFull, MaxVoiceCallBytes, MaxVoiceCallFrames)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO voice_chunks(conversation_id,call_id,seq,text,frames,frame_total,text_total,created_ns) VALUES (?,?,?,'',?,?,?,?)`,
		conversation, call, seq, string(encoded), frameTotal, textTotal, time.Now().UnixNano()); err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("append voice: %w", err)
	}
	return true, nil
}

// VoiceCalls reads up to MaxVoicePageCalls calls of conversation, newest
// first, whose cursor is below before (0 reads from the newest), ending early
// after MaxVoicePageBytes of stored transcript. next is the cursor for the
// following page, 0 when no older call exists.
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
	size := 0
	for i := range calls {
		if i == MaxVoicePageCalls || size >= MaxVoicePageBytes {
			return calls[:i], calls[i-1].Cursor, nil
		}
		read, err := readVoiceCall(ctx, tx, conversation, &calls[i])
		if err != nil {
			return nil, 0, fmt.Errorf("voice calls: %w", err)
		}
		size += read
	}
	return calls, 0, nil
}

// readVoiceCall fills call from its chunks and answers their stored size.
func readVoiceCall(ctx context.Context, tx *sql.Tx, conversation string, call *VoiceCall) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT text,frames FROM voice_chunks WHERE conversation_id=? AND call_id=? ORDER BY seq`, conversation, call.ID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var text strings.Builder
	size := 0
	for rows.Next() {
		var chunk string
		var frames sql.NullString
		if err = rows.Scan(&chunk, &frames); err != nil {
			return 0, err
		}
		size += len(chunk) + len(frames.String)
		if !frames.Valid {
			text.WriteString(chunk)
			continue
		}
		var batch []VoiceFrame
		if err = json.Unmarshal([]byte(frames.String), &batch); err != nil {
			return 0, err
		}
		call.Frames = append(call.Frames, batch...)
	}
	call.Text = text.String()
	return size, rows.Err()
}
