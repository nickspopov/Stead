package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const recallSnippetBytes = 300

// RecallHit is one model-visible recall match: identifiers and a snippet of
// the matching text or tool arguments, never provider data or images.
type RecallHit struct {
	ConversationID string `json:"conversation_id"`
	MessageID      int64  `json:"message_id"`
	Role           string `json:"role"`
	CreatedAt      string `json:"created_at,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	Snippet        string `json:"snippet"`
	Here           bool   `json:"here"`
}

// RecallSearch finds literal substrings (SQLite LIKE, ASCII case-insensitive)
// in message text, tool arguments and tool results, newest first, unranked.
// An empty only searches every conversation; otherwise only that one. here
// marks hits in the caller's conversation.
func (s *Store) RecallSearch(ctx context.Context, query, only, here string, limit int) ([]RecallHit, error) {
	if query == "" {
		return nil, errors.New("store: empty recall query")
	}
	if limit < 1 || limit > 50 {
		return nil, errors.New("store: recall limit must be 1..50")
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(query) + "%"
	where := `(text LIKE ?1 ESCAPE '\' OR arguments LIKE ?1 ESCAPE '\')`
	args := []any{pattern, limit}
	if only != "" {
		where += ` AND conversation_id=?3`
		args = append(args, only)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,id,role,tool_name,text,arguments,COALESCE(created_ns,0) FROM messages WHERE `+where+` ORDER BY id DESC LIMIT ?2`, args...)
	if err != nil {
		return nil, fmt.Errorf("recall: %w", err)
	}
	defer rows.Close()
	hits := []RecallHit{}
	for rows.Next() {
		var hit RecallHit
		var text, arguments string
		var created int64
		if err := rows.Scan(&hit.ConversationID, &hit.MessageID, &hit.Role, &hit.ToolName, &text, &arguments, &created); err != nil {
			return nil, fmt.Errorf("recall: %w", err)
		}
		if created > 0 {
			hit.CreatedAt = time.Unix(0, created).UTC().Format(time.RFC3339)
		}
		if !strings.Contains(asciiLower(text), asciiLower(query)) && arguments != "" {
			text = arguments
		}
		hit.Snippet = Snippet(text, query, recallSnippetBytes)
		hit.Here = hit.ConversationID == here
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

const (
	// MaxRecallBytes bounds the JSON encoding of one recall.read or
	// recall.summaries page, under the 256 KiB host result bound with room
	// for the result envelope.
	MaxRecallBytes     = 200000
	DefaultRecallBytes = 50000
	// MinRecallBytes holds a message's metadata and at least one character.
	MinRecallBytes    = 2048
	maxRecallMessages = 200
)

// RecallMessage is one whole history row without provider data. Content is
// the row's text, or its tool arguments for a tool call. When Offset or
// Partial is set, Content is the slice [Offset, Offset+len) of ContentBytes.
type RecallMessage struct {
	ID           int64       `json:"id"`
	Role         string      `json:"role"`
	Source       *Source     `json:"source,omitempty"`
	CreatedAt    string      `json:"created_at,omitempty"`
	ToolCallID   string      `json:"tool_call_id,omitempty"`
	ToolName     string      `json:"tool_name,omitempty"`
	Content      string      `json:"content"`
	ContentBytes int         `json:"content_bytes"`
	Offset       int         `json:"offset,omitempty"`
	Partial      bool        `json:"partial,omitempty"`
	Images       []ImageInfo `json:"images,omitempty"`
	Audio        *ImageInfo  `json:"audio,omitempty"`
}

// RecallCursor continues a recall.read page; pass its fields back unchanged.
type RecallCursor struct {
	MessageID int64 `json:"message_id"`
	Through   int64 `json:"through"`
	Offset    int   `json:"offset,omitempty"`
}

// RecallPage is a chronological run of whole messages from one conversation.
type RecallPage struct {
	ConversationID string          `json:"conversation_id"`
	Messages       []RecallMessage `json:"messages"`
	Next           *RecallCursor   `json:"next"`
}

func validRecallBytes(maxBytes int) error {
	if maxBytes < MinRecallBytes || maxBytes > MaxRecallBytes {
		return fmt.Errorf("store: max_bytes must be %d..%d", MinRecallBytes, MaxRecallBytes)
	}
	return nil
}

// encodedLen is the size of s as a JSON string body (encoding/json escaping).
func encodedLen(s string) int {
	n := 0
	for _, r := range s {
		n += runeEncodedLen(r)
	}
	return n
}

func runeEncodedLen(r rune) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t' || r == '\b' || r == '\f':
		return 2
	case r < 0x20 || r == '<' || r == '>' || r == '&' || r == utf8.RuneError || r == '\u2028' || r == '\u2029':
		return 6
	}
	return utf8.RuneLen(r)
}

// encodedPrefix returns the longest prefix of s, cut on a rune boundary, whose
// JSON string body fits budget bytes.
func encodedPrefix(s string, budget int) int {
	used := 0
	for i, r := range s {
		used += runeEncodedLen(r)
		if used > budget {
			return i
		}
	}
	return len(s)
}

// RecallRead returns messageID and the rows around it in its conversation:
// before earlier rows, then through the row with ID through when it is set,
// else after later rows. Rows are whole while the JSON page fits maxBytes; a
// single larger row pages by byte offset. Next is nil on the last page and
// always advances. With only set, rows of other conversations read as missing.
func (s *Store) RecallRead(ctx context.Context, only string, messageID, through int64, before, after, offset, maxBytes int) (RecallPage, error) {
	if before < 0 || before > maxRecallMessages || after < 0 || after > maxRecallMessages || offset < 0 {
		return RecallPage{}, fmt.Errorf("store: before and after must be 0..%d and offset non-negative", maxRecallMessages)
	}
	if err := validRecallBytes(maxBytes); err != nil {
		return RecallPage{}, err
	}
	if through != 0 && (through < messageID || after != 0) {
		return RecallPage{}, errors.New("store: through must be at or after message_id and excludes after")
	}
	if offset > 0 && before > 0 {
		return RecallPage{}, errors.New("store: offset continues one message and excludes before")
	}
	page := RecallPage{Messages: []RecallMessage{}}
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM messages WHERE id=?1 AND (?2='' OR conversation_id=?2)`, messageID, only).Scan(&page.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return RecallPage{}, fmt.Errorf("message %d: %w", messageID, ErrNotFound)
	}
	if err != nil {
		return RecallPage{}, fmt.Errorf("recall read: %w", err)
	}
	first := messageID
	if before > 0 {
		if err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(id),?2) FROM (SELECT id FROM messages WHERE conversation_id=?1 AND id<?2 ORDER BY id DESC LIMIT ?3)`, page.ConversationID, messageID, before).Scan(&first); err != nil {
			return RecallPage{}, fmt.Errorf("recall read: %w", err)
		}
	}
	last := through
	if last == 0 {
		if err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),?2) FROM (SELECT id FROM messages WHERE conversation_id=?1 AND id>?2 ORDER BY id LIMIT ?3)`, page.ConversationID, messageID, after).Scan(&last); err != nil {
			return RecallPage{}, fmt.Errorf("recall read: %w", err)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,role,text,tool_call_id,tool_name,arguments,COALESCE(images,''),COALESCE(json_extract(audio,'$.mimeType'),''),COALESCE(length(rtrim(json_extract(audio,'$.data'),'=')),0),source,COALESCE(created_ns,0) FROM messages WHERE conversation_id=? AND id>=? AND id<=? ORDER BY id LIMIT ?`, page.ConversationID, first, last, maxRecallMessages+1)
	if err != nil {
		return RecallPage{}, fmt.Errorf("recall read: %w", err)
	}
	defer rows.Close()
	// The envelope and a cursor take at most this much.
	used := 200 + len(page.ConversationID)
	for rows.Next() {
		var m RecallMessage
		var text, arguments, images, audioMIME, source string
		var created int64
		var audioData int
		if err := rows.Scan(&m.ID, &m.Role, &text, &m.ToolCallID, &m.ToolName, &arguments, &images, &audioMIME, &audioData, &source, &created); err != nil {
			return RecallPage{}, fmt.Errorf("recall read: %w", err)
		}
		if len(page.Messages) == maxRecallMessages {
			page.Next = &RecallCursor{MessageID: m.ID, Through: last}
			break
		}
		if m.Images, err = imageInfo(images); err != nil {
			return RecallPage{}, fmt.Errorf("message %d images: %w", m.ID, err)
		}
		if audioMIME != "" {
			m.Audio = &ImageInfo{MIME: audioMIME, Bytes: audioData * 3 / 4}
		}
		if source != "" {
			m.Source = &Source{}
			if err := json.Unmarshal([]byte(source), m.Source); err != nil {
				return RecallPage{}, fmt.Errorf("message %d source: %w", m.ID, err)
			}
			m.Source.VoiceContext = ""
		}
		if created > 0 {
			m.CreatedAt = time.Unix(0, created).UTC().Format(time.RFC3339)
		}
		content := text
		if content == "" {
			content = arguments
		}
		m.ContentBytes = len(content)
		if m.ID == messageID {
			m.Offset = min(offset, len(content))
			for m.Offset < len(content) && !utf8.RuneStart(content[m.Offset]) {
				m.Offset++
			}
		}
		content = content[m.Offset:]
		m.Partial = true // reserves the field's bytes in the metadata size
		metadata, err := json.Marshal(m)
		if err != nil {
			return RecallPage{}, fmt.Errorf("recall read: %w", err)
		}
		m.Partial = false
		room := maxBytes - used - len(metadata) - 1
		if size := encodedLen(content); size <= room {
			used += len(metadata) + size + 1
		} else {
			if len(page.Messages) > 0 {
				page.Next = &RecallCursor{MessageID: m.ID, Through: last}
				break
			}
			end := encodedPrefix(content, room)
			if end == 0 {
				return RecallPage{}, fmt.Errorf("store: max_bytes %d cannot hold message %d's metadata and one character", maxBytes, m.ID)
			}
			content, m.Partial = content[:end], true
			page.Next = &RecallCursor{MessageID: m.ID, Through: last, Offset: m.Offset + end}
		}
		m.Content = content
		page.Messages = append(page.Messages, m)
		if page.Next != nil {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return RecallPage{}, fmt.Errorf("recall read: %w", err)
	}
	return page, nil
}

// imageInfo describes stored images by MIME type and decoded size, never bytes.
func imageInfo(raw string) ([]ImageInfo, error) {
	if raw == "" {
		return nil, nil
	}
	var images []struct {
		MIME string `json:"mimeType"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &images); err != nil {
		return nil, err
	}
	out := make([]ImageInfo, len(images))
	for i, image := range images {
		out[i] = ImageInfo{MIME: image.MIME, Bytes: len(image.Data) / 4 * 3}
	}
	return out, nil
}
