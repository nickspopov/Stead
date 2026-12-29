package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"modernc.org/sqlite"
)

const recallSnippetBytes = 300

// RecallHit is one model-visible recall match: identifiers and a snippet of
// the matching text or tool arguments, never provider data or images.
type RecallHit struct {
	ConversationID string        `json:"conversation_id"`
	MessageID      int64         `json:"message_id"`
	Role           string        `json:"role"`
	CreatedAt      string        `json:"created_at,omitempty"`
	ToolName       string        `json:"tool_name,omitempty"`
	Source         *RecallSource `json:"source,omitempty"`
	Snippet        string        `json:"snippet"`
	Here           bool          `json:"here"`
}

// RecallSearch is the list form of RecallSearchPage without filters: newest
// hits of query, in only when it is set, with here marking the caller's
// conversation.
func (s *Store) RecallSearch(ctx context.Context, query, only, here string, limit int) ([]RecallHit, error) {
	page, err := s.RecallSearchPage(ctx, RecallSearchQuery{Query: query, Only: only, Here: here, Limit: limit})
	return page.Hits, err
}

// RecallSource is a row's recorded provenance, not proof of who wrote the
// matching words: a row can quote others.
type RecallSource struct {
	Kind     string `json:"kind,omitempty"`
	Via      string `json:"via,omitempty"`
	ID       string `json:"id,omitempty"`
	Relation string `json:"relation,omitempty"`
	Event    string `json:"event,omitempty"`
}

// RecallSourceFilter selects rows by recorded provenance: set fields match
// exactly and rows stored without a source never match. Kind owner further
// takes only rows the owner sent, as internal/context requester does: user
// rows without a host event, and from Slack only with relation owner (older
// Slack rows did not check the sender).
type RecallSourceFilter struct {
	Kind     string `json:"kind,omitempty"`
	Via      string `json:"via,omitempty"`
	ID       string `json:"id,omitempty"`
	Relation string `json:"relation,omitempty"`
}

// RecallSearchQuery selects hits for RecallSearchPage. Only restricts the
// search to one conversation; From and Through bound message IDs inclusively
// when non-zero; Here marks hits in the caller's conversation. CaseFold
// matches under Unicode full case folding instead of ASCII LIKE. Page adds
// each hit's source and NextThrough.
type RecallSearchQuery struct {
	Query         string
	Only, Here    string
	Source        RecallSourceFilter
	From, Through int64
	CaseFold      bool
	Page          bool
	Limit         int
}

// RecallHitPage is one page of hits, newest first. NextThrough, when set, is
// the Through of the next page with the same query.
type RecallHitPage struct {
	Hits        []RecallHit `json:"hits"`
	NextThrough int64       `json:"next_through,omitempty"`
}

// RecallSearchPage finds literal substrings in message text, tool arguments
// and tool results, newest first, unranked. All filters apply before the
// limit. By default the query matches as SQLite LIKE (ASCII case-insensitive);
// with CaseFold both sides are compared after Unicode full case folding,
// without normalization. Snippets are always cut from the original text.
func (s *Store) RecallSearchPage(ctx context.Context, q RecallSearchQuery) (RecallHitPage, error) {
	if q.Query == "" {
		return RecallHitPage{}, errors.New("store: empty recall query")
	}
	if q.Limit < 1 || q.Limit > 50 {
		return RecallHitPage{}, errors.New("store: recall limit must be 1..50")
	}
	if q.From < 0 || q.Through < 0 || q.Through != 0 && q.From > q.Through {
		return RecallHitPage{}, errors.New("store: recall range must satisfy 0 <= from <= through")
	}
	var where []string
	var args []any
	if q.CaseFold {
		folded := cases.Fold().String(q.Query)
		where = append(where, `(stead_casefold_contains(text,?) OR stead_casefold_contains(arguments,?))`)
		args = append(args, folded, folded)
	} else {
		pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q.Query) + "%"
		where = append(where, `(text LIKE ? ESCAPE '\' OR arguments LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	if q.Only != "" {
		where = append(where, `conversation_id=?`)
		args = append(args, q.Only)
	}
	if q.From > 0 {
		where = append(where, `id>=?`)
		args = append(args, q.From)
	}
	if q.Through > 0 {
		where = append(where, `id<=?`)
		args = append(args, q.Through)
	}
	for _, field := range []struct{ path, value string }{{"kind", q.Source.Kind}, {"via", q.Source.Via}, {"id", q.Source.ID}, {"relation", q.Source.Relation}} {
		if field.value != "" {
			where = append(where, `CASE WHEN source<>'' THEN json_extract(source,'$.`+field.path+`') END=?`)
			args = append(args, field.value)
		}
	}
	if q.Source.Kind == "owner" {
		where = append(where, `role='user' AND CASE WHEN source<>'' THEN COALESCE(json_extract(source,'$.event'),'')='' AND (COALESCE(json_extract(source,'$.via'),'')<>'slack' OR COALESCE(json_extract(source,'$.relation'),'')='owner') END`)
	}
	source, limit := `''`, q.Limit
	if q.Page {
		source, limit = `source`, q.Limit+1
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,id,role,tool_name,text,arguments,`+source+`,COALESCE(created_ns,0) FROM messages WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return RecallHitPage{}, fmt.Errorf("recall: %w", err)
	}
	defer rows.Close()
	page := RecallHitPage{Hits: []RecallHit{}}
	for rows.Next() {
		var hit RecallHit
		var text, arguments, source string
		var created int64
		if err := rows.Scan(&hit.ConversationID, &hit.MessageID, &hit.Role, &hit.ToolName, &text, &arguments, &source, &created); err != nil {
			return RecallHitPage{}, fmt.Errorf("recall: %w", err)
		}
		if len(page.Hits) == q.Limit {
			page.NextThrough = page.Hits[q.Limit-1].MessageID - 1
			break
		}
		if source != "" {
			hit.Source = &RecallSource{}
			if err := json.Unmarshal([]byte(source), hit.Source); err != nil {
				return RecallHitPage{}, fmt.Errorf("message %d source: %w", hit.MessageID, err)
			}
			if *hit.Source == (RecallSource{}) {
				hit.Source = nil
			}
		}
		if created > 0 {
			hit.CreatedAt = time.Unix(0, created).UTC().Format(time.RFC3339)
		}
		if q.CaseFold {
			at := casefoldIndex(text, q.Query)
			if at < 0 && arguments != "" {
				text, at = arguments, casefoldIndex(arguments, q.Query)
			}
			hit.Snippet = snippetAt(text, max(0, at), len(q.Query), recallSnippetBytes)
		} else {
			if !strings.Contains(asciiLower(text), asciiLower(q.Query)) && arguments != "" {
				text = arguments
			}
			hit.Snippet = Snippet(text, q.Query, recallSnippetBytes)
		}
		hit.Here = hit.ConversationID == q.Here
		page.Hits = append(page.Hits, hit)
	}
	if err := rows.Err(); err != nil {
		return RecallHitPage{}, fmt.Errorf("recall: %w", err)
	}
	return page, nil
}

func init() {
	sqlite.MustRegisterFunction("stead_casefold_contains", &sqlite.FunctionImpl{
		NArgs:         2,
		Deterministic: true,
		// The callback keeps neither argument, so SQLite memory is read in place.
		VolatileArgs: true,
		Scalar: func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			text, _ := args[0].(string)
			folded, _ := args[1].(string)
			return strings.Contains(cases.Fold().String(text), folded), nil
		},
	})
}

// casefoldIndex is the byte offset in text of the rune where the first match
// of query under full case folding begins, or -1.
func casefoldIndex(text, query string) int {
	fold := cases.Fold()
	var folded strings.Builder
	var origin []int
	for i, r := range text {
		f := fold.String(string(r))
		folded.WriteString(f)
		for range len(f) {
			origin = append(origin, i)
		}
	}
	at := strings.Index(folded.String(), fold.String(query))
	if at < 0 {
		return -1
	}
	return origin[at]
}

// Snippet returns at most size bytes of text centred on the first ASCII
// case-insensitive occurrence of query, cut on rune boundaries; the head when
// query does not occur.
func Snippet(text, query string, size int) string {
	return snippetAt(text, max(0, strings.Index(asciiLower(text), asciiLower(query))), len(query), size)
}

func snippetAt(text string, start, length, size int) string {
	if len(text) <= size {
		return text
	}
	start -= (size - min(length, size)) / 2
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
			m.Source.VoiceContext, m.Source.ReminderNote = "", ""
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

// RecallMedia returns one whole message, media included, for the host to show
// again; its media never enter a page. With only set, messages of other
// conversations read as missing, like RecallRead.
func (s *Store) RecallMedia(ctx context.Context, only string, messageID int64) (Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE id=?1 AND (?2='' OR conversation_id=?2)`, messageID, only))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, fmt.Errorf("message %d: %w", messageID, ErrNotFound)
	}
	if err != nil {
		return Message{}, fmt.Errorf("recall media: %w", err)
	}
	return m, nil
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
