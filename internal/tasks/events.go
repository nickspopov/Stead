package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

// ErrRecipientCancelled is terminal admission rejection. Host notification
// callers should acknowledge/discard it, not retry a cancelled child forever.
var ErrRecipientCancelled = errors.New("tasks: event recipient cancelled")

// Enqueue admits a host-owned event into the existing execution queue. It is
// internal Go API, not an A2A bypass exposed to the model. The event key must be
// stable across retries; terminal receipts are returned without reexecution.
// source is recorded on the work row and becomes the history row's source.
func (s *Service) Enqueue(ctx context.Context, conversation, dedupKey, text string, source store.Source) (Admission, error) {
	return s.EnqueueWithMode(ctx, conversation, dedupKey, text, "follow_up", source)
}

// EnqueueWithMode is Enqueue with an explicit delivery mode. steer lets an
// active run absorb the input at its next tool-safe boundary (SteerExcept);
// otherwise, and for follow_up, it runs as its own next turn.
func (s *Service) EnqueueWithMode(ctx context.Context, conversation, dedupKey, text, mode string, source store.Source) (Admission, error) {
	// text may be empty for an image-only input; the host checks that an
	// input has text or attachments.
	if conversation == "" || dedupKey == "" {
		return Admission{}, errors.New("tasks: conversation and event key required")
	}
	if mode != "steer" && mode != "follow_up" {
		return Admission{}, errors.New("tasks: delivery mode must be steer or follow_up")
	}
	// Owner input from a local client answers locally, also in a Slack-routed root.
	destination := ""
	if source.Kind != "owner" || (source.Via != "local" && source.Via != "voice") {
		var err error
		if destination, err = s.destination(ctx, conversation); err != nil {
			return Admission{}, err
		}
	}
	epoch, fenceErr := s.epoch(ctx, conversation, 0)
	if fenceErr != nil && !errors.Is(fenceErr, ErrFenced) {
		return Admission{}, fenceErr
	}
	if want := input.ResidentEpoch(ctx); want != 0 && fenceErr == nil && epoch != want {
		fenceErr = ErrFenced
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Admission{}, err
	}
	defer tx.Rollback()
	a := Admission{RecipientID: conversation}
	var prior, priorMode string
	err = tx.QueryRowContext(ctx, `SELECT id,status,result,error,prompt,delivery_mode FROM work WHERE sender_id='' AND conversation_id=? AND dedup_key=?`, conversation, dedupKey).Scan(&a.ID, &a.Status, &a.Result, &a.Error, &prior, &priorMode)
	if err == nil {
		if prior != text || priorMode != mode {
			return Admission{}, errors.New("tasks: event key reused with different text")
		}
		return a, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Admission{}, err
	}
	if fenceErr != nil {
		return Admission{}, fenceErr
	}
	var child, cancelled int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(CASE WHEN status IN ('cancelled','deleted') THEN 1 END) FROM agents WHERE id=?`, conversation).Scan(&child, &cancelled); err != nil {
		return Admission{}, err
	}
	if cancelled != 0 {
		return Admission{}, ErrRecipientCancelled
	}
	a.ID = id()
	a.Status = "pending"
	now := time.Now().UnixNano()
	// A subagent's resumed final has no transport; its parent receives it as an update.
	notifyParent := child != 0 && destination == ""
	if _, err = tx.ExecContext(ctx, `INSERT INTO work(id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns,destination,notify_parent,delivery_mode,source,epoch) VALUES(?,?,?,?,'pending',?,?,?,?,?,?,?)`, a.ID, conversation, dedupKey, text, now, now, destination, notifyParent, mode, encodeSource(source), epoch); err != nil {
		return Admission{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agents SET status='pending' WHERE id=? AND status<>'running'`, conversation); err != nil {
		return Admission{}, err
	}
	return a, tx.Commit()
}

// InputSource returns the source recorded when the work behind a "task:"
// input key was admitted. Work admitted before sources existed reads as zero.
func (s *Service) InputSource(ctx context.Context, inputKey string) (store.Source, error) {
	var raw string
	work := strings.TrimPrefix(inputKey, "task:")
	err := s.db.QueryRowContext(ctx, `SELECT source FROM work WHERE id=?`, work).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Source{}, nil
	}
	if err != nil {
		return store.Source{}, err
	}
	return rowSource(work, raw)
}

// InputDedupKey returns the dedup key of the host-owned work behind a "task:"
// input key, or "" when there is none.
func (s *Service) InputDedupKey(ctx context.Context, inputKey string) (string, error) {
	var key sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT dedup_key FROM work WHERE id=? AND sender_id=''`, strings.TrimPrefix(inputKey, "task:")).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key.String, err
}

// The zero source is stored as an empty string, like store messages.
func encodeSource(source store.Source) string {
	if source == (store.Source{}) {
		return ""
	}
	data, _ := json.Marshal(source)
	return string(data)
}

func decodeSource(raw string) (store.Source, error) {
	var source store.Source
	if raw == "" {
		return source, nil
	}
	err := json.Unmarshal([]byte(raw), &source)
	return source, err
}

// rowSource is the source of the history row for work id: the source
// recorded at admission, with the work id.
func rowSource(id, raw string) (store.Source, error) {
	source, err := decodeSource(raw)
	if source != (store.Source{}) {
		source.WorkID = id
	}
	return source, err
}
