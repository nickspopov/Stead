package store

import (
	"context"
	"database/sql"
	"fmt"
)

// A history walk page ends after walkPageRows rows or once its text and media
// reach walkPageBytes, whichever comes first.
const (
	walkPageRows  = 256
	walkPageBytes = 4 << 20
)

// TimedRange is TimedMessagesFrom limited to IDs first..last inclusive.
func (s *Store) TimedRange(ctx context.Context, conversation string, first, last int64) ([]Message, error) {
	return s.messagesFrom(ctx, conversation, first, last, true, nil)
}

// TimedRangeWithout is TimedRange with no images or audio on the messages
// without, whose bytes are not loaded.
func (s *Store) TimedRangeWithout(ctx context.Context, conversation string, first, last int64, without []int64) ([]Message, error) {
	return s.messagesFrom(ctx, conversation, first, last, true, without)
}

// ResidentFolds returns every fold (level >= 1) of a conversation, by FromID
// ascending and, at one start, higher levels first.
func (s *Store) ResidentFolds(ctx context.Context, conversation string) ([]SummaryRecord, error) {
	return s.folds(ctx, `SELECT `+summaryColumns+` FROM summaries WHERE conversation_id=? AND level>=1 ORDER BY from_id, level DESC`, conversation)
}

// ResidentFoldsAfter returns the folds of a conversation with an ID greater
// than after, by ID, through the conversation/ID index.
func (s *Store) ResidentFoldsAfter(ctx context.Context, conversation string, after int64) ([]SummaryRecord, error) {
	return s.folds(ctx, residentFoldsAfterQuery, conversation, after)
}

const residentFoldsAfterQuery = `SELECT ` + summaryColumns + ` FROM summaries INDEXED BY summaries_conversation WHERE conversation_id=? AND id>? AND level>=1 ORDER BY id`

func (s *Store) folds(ctx context.Context, query string, args ...any) ([]SummaryRecord, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read folds: %w", err)
	}
	defer rows.Close()
	folds := []SummaryRecord{}
	for rows.Next() {
		r, err := scanSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("read folds: %w", err)
		}
		folds = append(folds, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read folds: %w", err)
	}
	return folds, nil
}

// WalkResidentHistory calls visit with consecutive pages of the conversation's
// timed, reply-resolved messages from ID first through the highest ID present
// when the walk starts. Rows carry no ProviderData; a page may split a tool
// call from its result. visit owns each page; its error ends the walk.
func (s *Store) WalkResidentHistory(ctx context.Context, conversation string, first int64, visit func([]Message) error) error {
	if err := conversationExists(ctx, s.db, conversation); err != nil {
		return fmt.Errorf("walk history: %w", err)
	}
	var high sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM messages WHERE conversation_id=?`, conversation).Scan(&high); err != nil {
		return fmt.Errorf("walk history: %w", err)
	}
	for next := first; high.Valid && next <= high.Int64; {
		page, err := s.historyPage(ctx, conversation, next, high.Int64)
		if err != nil {
			return fmt.Errorf("walk history: %w", err)
		}
		if len(page) == 0 {
			return nil
		}
		if err = visit(page); err != nil {
			return err
		}
		next = page[len(page)-1].ID + 1
	}
	return nil
}

func (s *Store) historyPage(ctx context.Context, conversation string, first, last int64) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,role,text,tool_call_id,tool_name,arguments,NULL,images,audio,source,COALESCE(created_ns,0)
FROM messages WHERE conversation_id=? AND id>=? AND id<=? ORDER BY id LIMIT ?`, conversation, first, last, walkPageRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page, size := []Message{}, 0
	for size < walkPageBytes && rows.Next() {
		var created int64
		m, err := scanMessage(rows, &created)
		if err != nil {
			return nil, err
		}
		m.CreatedNS = created
		size += len(m.Text) + len(m.Images) + len(m.Audio)
		page = append(page, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range page {
		if err := s.resolveReply(ctx, conversation, &page[i]); err != nil {
			return nil, err
		}
	}
	return page, nil
}
