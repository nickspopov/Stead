package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"
)

// summaryListing selects a record with its source messages' creation times.
const summaryListing = `SELECT ` + summaryColumns + `,
    (SELECT m.created_ns FROM messages m WHERE m.id=summaries.from_id) AS from_ns,
    (SELECT m.created_ns FROM messages m WHERE m.id=summaries.through_id) AS through_ns
FROM summaries`

// summaryEnvelope is the most a page's envelope and a plain cursor take.
const summaryEnvelope = 100

// SummaryPeriod selects Resident folds (level 1 or more) whose source
// messages overlap [SinceNS, UntilNS): the first message before UntilNS and
// the last at or after SinceNS. A zero bound or Level is not applied; a fold
// whose source time a bound needs is unknown does not match.
type SummaryPeriod struct {
	SinceNS int64
	UntilNS int64
	Level   int
}

// FoldPeriodCursor continues a FoldPeriod page with the same conversation,
// page size and filters; pass its fields back unchanged.
type FoldPeriodCursor struct {
	Conversation string `json:"conversation"`
	MaxBytes     int    `json:"max_bytes"`
	SummaryCursor
	Since string `json:"since,omitempty"`
	Until string `json:"until,omitempty"`
	Level int    `json:"level,omitempty"`
}

// SourcePoint is a message and its time (UTC RFC3339), null when unknown.
type SourcePoint struct {
	MessageID int64   `json:"message_id"`
	At        *string `json:"at"`
}

// FoldPeriodPage is part of a period's folds in creation order.
// FoldedThrough is the end of the newest level 1 fold, accepted or only
// prepared; later messages are in no fold. It is null without folds.
type FoldPeriodPage struct {
	Summaries     []SummaryView     `json:"summaries"`
	Next          *FoldPeriodCursor `json:"next"`
	FoldedThrough *SourcePoint      `json:"folded_through"`
}

// FoldPeriod lists the conversation's folds that match p, from the record
// with ID from at byte offset into its text, paged like Summaries.
func (s *Store) FoldPeriod(ctx context.Context, conversationID string, p SummaryPeriod, from int64, offset, maxBytes int) (FoldPeriodPage, error) {
	if err := validRecallBytes(maxBytes); err != nil {
		return FoldPeriodPage{}, err
	}
	if offset < 0 || p.SinceNS < 0 || p.UntilNS < 0 || p.Level < 0 || (p.UntilNS != 0 && p.UntilNS <= p.SinceNS) {
		return FoldPeriodPage{}, errors.New("store: invalid fold period")
	}
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return FoldPeriodPage{}, err
	}
	page := FoldPeriodPage{}
	var through int64
	var throughNS sql.NullInt64
	// level>=1 lets SQLite use the partial per-level start index.
	err := s.db.QueryRowContext(ctx, `SELECT through_id, (SELECT m.created_ns FROM messages m WHERE m.id=summaries.through_id) FROM summaries WHERE conversation_id=? AND level=1 AND level>=1 ORDER BY from_id DESC LIMIT 1`, conversationID).Scan(&through, &throughNS)
	if err == nil {
		page.FoldedThrough = &SourcePoint{MessageID: through, At: sourceTime(throughNS)}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return FoldPeriodPage{}, fmt.Errorf("list folds: %w", err)
	}
	cursor := FoldPeriodCursor{Conversation: conversationID, MaxBytes: maxBytes, SummaryCursor: SummaryCursor{From: math.MaxInt64, Offset: math.MaxInt}, Level: p.Level}
	if p.SinceNS != 0 {
		cursor.Since = time.Unix(0, p.SinceNS).UTC().Format(time.RFC3339Nano)
	}
	if p.UntilNS != 0 {
		cursor.Until = time.Unix(0, p.UntilNS).UTC().Format(time.RFC3339Nano)
	}
	extra, err := json.Marshal(struct {
		Next          FoldPeriodCursor `json:"next"`
		FoldedThrough *SourcePoint     `json:"folded_through"`
	}{cursor, page.FoldedThrough})
	if err != nil {
		return FoldPeriodPage{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (`+summaryListing+` WHERE conversation_id=?1 AND id>=?2 AND level>=1)
WHERE (?3=0 OR level=?3) AND (?4=0 OR through_ns>=?4) AND (?5=0 OR (from_ns>0 AND from_ns<?5)) ORDER BY id`, conversationID, from, p.Level, p.SinceNS, p.UntilNS)
	if err != nil {
		return FoldPeriodPage{}, fmt.Errorf("list folds: %w", err)
	}
	defer rows.Close()
	var next *SummaryCursor
	page.Summaries, next, err = pageSummaries(rows, offset, maxBytes, summaryEnvelope+len(extra))
	if next != nil {
		cursor.SummaryCursor = *next
		page.Next = &cursor
	}
	return page, err
}

func sourceTime(ns sql.NullInt64) *string {
	if !ns.Valid || ns.Int64 <= 0 {
		return nil
	}
	at := time.Unix(0, ns.Int64).UTC().Format(time.RFC3339)
	return &at
}

// pageSummaries reads summaryListing rows into views from byte offset into
// the first record's text while the page's JSON, with reserve bytes for the
// envelope and cursor, fits maxBytes; a record larger than a page is cut on
// a character boundary. The cursor is nil after the last row.
func pageSummaries(rows *sql.Rows, offset, maxBytes, reserve int) ([]SummaryView, *SummaryCursor, error) {
	views := []SummaryView{}
	used := reserve
	for rows.Next() {
		var r SummaryRecord
		var fromNS, throughNS sql.NullInt64
		if err := rows.Scan(&r.ID, &r.ConversationID, &r.FromID, &r.ThroughID, &r.PreviousID, &r.Text, &r.Model, &r.CreatedNS, &r.Level, &fromNS, &throughNS); err != nil {
			return nil, nil, fmt.Errorf("list summaries: %w", err)
		}
		v := SummaryView{SummaryRecord: r, FromAt: sourceTime(fromNS), ThroughAt: sourceTime(throughNS), TextBytes: len(r.Text)}
		if len(views) == 0 {
			v.TextOffset = min(offset, len(r.Text))
			for v.TextOffset < len(r.Text) && !utf8.RuneStart(r.Text[v.TextOffset]) {
				v.TextOffset++
			}
		}
		text := r.Text[v.TextOffset:]
		v.Text, v.Partial = "", true // reserves the fields' bytes in the metadata size
		metadata, err := json.Marshal(v)
		if err != nil {
			return nil, nil, err
		}
		v.Partial = false
		room := maxBytes - used - len(metadata) - 1
		if size := encodedLen(text); size <= room {
			used += len(metadata) + size + 1
			v.Text = text
			views = append(views, v)
			continue
		}
		if len(views) > 0 {
			return views, &SummaryCursor{From: r.ID}, nil
		}
		end := encodedPrefix(text, room)
		if end == 0 {
			return nil, nil, fmt.Errorf("store: max_bytes %d cannot hold summary %d's metadata and one character", maxBytes, r.ID)
		}
		v.Text, v.Partial = text[:end], true
		return append(views, v), &SummaryCursor{From: r.ID, Offset: v.TextOffset + end}, nil
	}
	return views, nil, rows.Err()
}
