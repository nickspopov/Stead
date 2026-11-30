package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const recallSnippetBytes = 300

// RecallHit is one model-visible recall match: identifiers and a snippet of
// the message text around the first match, never provider data or images.
type RecallHit struct {
	ConversationID string `json:"conversation_id"`
	MessageID      int64  `json:"message_id"`
	Role           string `json:"role"`
	CreatedAt      string `json:"created_at,omitempty"`
	Snippet        string `json:"snippet"`
}

// Recall finds literal substrings in message text with SQLite LIKE (ASCII
// case-insensitive) across all conversations, newest first, unranked.
func (s *Store) Recall(ctx context.Context, query string, limit int) ([]RecallHit, error) {
	if query == "" {
		return nil, errors.New("store: empty recall query")
	}
	if limit < 1 || limit > 50 {
		return nil, errors.New("store: recall limit must be 1..50")
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(query) + "%"
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,id,role,text,COALESCE(created_ns,0) FROM messages WHERE text LIKE ? ESCAPE '\' ORDER BY id DESC LIMIT ?`, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("recall: %w", err)
	}
	defer rows.Close()
	hits := []RecallHit{}
	for rows.Next() {
		var hit RecallHit
		var text string
		var created int64
		if err := rows.Scan(&hit.ConversationID, &hit.MessageID, &hit.Role, &text, &created); err != nil {
			return nil, fmt.Errorf("recall: %w", err)
		}
		if created > 0 {
			hit.CreatedAt = time.Unix(0, created).UTC().Format(time.RFC3339)
		}
		hit.Snippet = Snippet(text, query, recallSnippetBytes)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recall: %w", err)
	}
	return hits, nil
}

// Snippet returns at most size bytes of text centred on the first ASCII
// case-insensitive occurrence of query, cut on rune boundaries; the head when
// query does not occur.
func Snippet(text, query string, size int) string {
	if len(text) <= size {
		return text
	}
	start := max(0, strings.Index(asciiLower(text), asciiLower(query)))
	start -= (size - min(len(query), size)) / 2
	start = min(max(0, start), len(text)-size)
	end := start + size
	for start > 0 && !utf8.RuneStart(text[start]) {
		start++
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[start:end]
}

// asciiLower folds only ASCII letters, like SQLite LIKE, keeping byte offsets.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// RecallWindow is a message and its neighbours in one conversation.
type RecallWindow struct {
	ConversationID string        `json:"conversation_id"`
	Messages       []MessageView `json:"messages"`
}

// aroundBudget bounds the clipped field bytes of one window, so the result
// stays under the 256 KiB host result bound even when JSON escaping doubles it.
const aroundBudget = 120000

// Around returns up to before rows preceding messageID, the row itself and up
// to after rows following it, chronologically. Each of the six clipped fields
// gets at most 2000 bytes, less for wide windows to stay within aroundBudget.
func (s *Store) Around(ctx context.Context, messageID int64, before, after int) (RecallWindow, error) {
	if before < 0 || before > 10 || after < 0 || after > 10 {
		return RecallWindow{}, errors.New("store: before and after must be 0..10")
	}
	bytes := min(2000, aroundBudget/(6*(before+after+1)))
	var window RecallWindow
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM messages WHERE id=?`, messageID).Scan(&window.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return RecallWindow{}, fmt.Errorf("message %d: %w", messageID, ErrNotFound)
	}
	if err != nil {
		return RecallWindow{}, fmt.Errorf("recall around: %w", err)
	}
	older, _, err := s.MessagePage(ctx, window.ConversationID, messageID, max(before, 1), bytes)
	if err != nil {
		return RecallWindow{}, err
	}
	newer, _, err := s.MessagesAfter(ctx, window.ConversationID, messageID-1, after+1, bytes)
	if err != nil {
		return RecallWindow{}, err
	}
	window.Messages = append(older[len(older)-min(before, len(older)):], newer...)
	return window, nil
}
