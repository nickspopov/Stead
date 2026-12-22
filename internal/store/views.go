package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/input"
)

// Views are bounded read projections for local clients. They never return
// provider data or image bytes, and truncate long text inside SQLite so a huge
// row is not loaded to render a preview.

// Clipped is a possibly truncated UTF-8 prefix and the stored size in bytes.
type Clipped struct {
	Text  string `json:"text"`
	Bytes int    `json:"bytes"`
}

// Truncated reports whether Text is shorter than the stored value.
func (c Clipped) Truncated() bool { return len(c.Text) < c.Bytes }

// clipBytes cuts a SQLite character prefix to at most max bytes on a rune boundary.
func clipBytes(text string, max int) string {
	if len(text) <= max {
		return text
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// MessageView is one history row without opaque provider data. For an
// assistant tool call, Code is the python_repl code argument. For a tool
// result whose text is a JSON object, the kernel fields are extracted.
type MessageView struct {
	ID         int64   `json:"id"`
	Role       string  `json:"role"`
	Text       Clipped `json:"text"`
	ToolCallID string  `json:"toolCallId,omitempty"`
	ToolName   string  `json:"toolName,omitempty"`
	Code       Clipped `json:"code"`
	Stdout     Clipped `json:"stdout"`
	Stderr     Clipped `json:"stderr"`
	Value      Clipped `json:"value"`
	Error      Clipped `json:"error"`
	Images     int     `json:"images"`
	// Attachments describes the stored images in order; bytes are not read.
	Attachments []ImageInfo `json:"attachments,omitempty"`
	// Files are an owner row's attachments in input order (see Message.Files).
	Files []input.File `json:"files,omitempty"`
	// Source is nil, CreatedNS zero and RunID empty for rows stored before provenance.
	Source    *Source `json:"source,omitempty"`
	CreatedNS int64   `json:"createdNs,omitempty"`
	RunID     string  `json:"runId,omitempty"`
}

// ImageInfo describes one stored image: its claimed MIME type and decoded size
// computed from the base64 length.
type ImageInfo struct {
	MIME  string `json:"mime"`
	Bytes int    `json:"bytes"`
}

const (
	MaxViewPage  = 200
	MaxViewBytes = 64 << 10
)

func validView(limit, bytes int) error {
	if limit < 1 || limit > MaxViewPage {
		return fmt.Errorf("store: page limit must be 1..%d", MaxViewPage)
	}
	if bytes < 1 || bytes > MaxViewBytes {
		return fmt.Errorf("store: text limit must be 1..%d bytes", MaxViewBytes)
	}
	return nil
}

// clip selects at most ? characters of x and its size in bytes, NULL as empty.
// A character prefix never splits UTF-8; Go then trims it to the byte limit.
func clip(x string) string {
	return "COALESCE(substr(" + x + ",1,?),''),COALESCE(length(CAST(" + x + " AS BLOB)),0)"
}

var messageViewColumns = "id,role," + clip("text") + ",tool_call_id,tool_name," +
	clip("CASE WHEN role='assistant' AND tool_call_id<>'' AND json_valid(arguments) THEN json_extract(arguments,'$.code') END") + "," +
	clip("CASE WHEN role='tool' AND json_valid(text) AND json_type(text)='object' THEN json_extract(text,'$.stdout') END") + "," +
	clip("CASE WHEN role='tool' AND json_valid(text) AND json_type(text)='object' THEN json_extract(text,'$.stderr') END") + "," +
	clip("CASE WHEN role='tool' AND json_valid(text) AND json_type(text)='object' THEN json_extract(text,'$.value') END") + "," +
	clip("CASE WHEN role='tool' AND json_valid(text) AND json_type(text)='object' THEN json_extract(text,'$.error') END") + "," +
	"CASE WHEN images IS NOT NULL AND json_valid(images) AND json_type(images)='array' THEN (SELECT json_group_array(json_object(" +
	"'mime',COALESCE(json_extract(value,'$.mimeType'),'')," +
	"'bytes',COALESCE(length(json_extract(value,'$.data'))/4*3-(substr(json_extract(value,'$.data'),-1)='=')-(substr(json_extract(value,'$.data'),-2)='=='),0)" +
	") ORDER BY key) FROM json_each(images)) ELSE '' END," +
	"source,COALESCE(created_ns,0),COALESCE(run_id,''),COALESCE(files,'')"

func scanMessageViews(rows *sql.Rows, max int) ([]MessageView, error) {
	defer rows.Close()
	out := []MessageView{}
	for rows.Next() {
		var m MessageView
		var source, images, files string
		if err := rows.Scan(&m.ID, &m.Role, &m.Text.Text, &m.Text.Bytes, &m.ToolCallID, &m.ToolName, &m.Code.Text, &m.Code.Bytes,
			&m.Stdout.Text, &m.Stdout.Bytes, &m.Stderr.Text, &m.Stderr.Bytes, &m.Value.Text, &m.Value.Bytes, &m.Error.Text, &m.Error.Bytes, &images,
			&source, &m.CreatedNS, &m.RunID, &files); err != nil {
			return nil, err
		}
		if images != "" {
			if err := json.Unmarshal([]byte(images), &m.Attachments); err != nil {
				return nil, fmt.Errorf("message %d images: %w", m.ID, err)
			}
			m.Images = len(m.Attachments)
		}
		if files != "" {
			if err := json.Unmarshal([]byte(files), &m.Files); err != nil {
				return nil, fmt.Errorf("message %d files: %w", m.ID, err)
			}
		}
		if source != "" {
			m.Source = &Source{}
			if err := json.Unmarshal([]byte(source), m.Source); err != nil {
				return nil, fmt.Errorf("message %d source: %w", m.ID, err)
			}
		}
		for _, field := range []*Clipped{&m.Text, &m.Code, &m.Stdout, &m.Stderr, &m.Value, &m.Error} {
			field.Text = clipBytes(field.Text, max)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func clipArgs(bytes int) []any {
	args := make([]any, 6)
	for i := range args {
		args[i] = bytes
	}
	return args
}

// MessagePage returns up to limit rows with ID < before (before <= 0 means the
// newest rows), in chronological order. more reports older rows exist.
func (s *Store) MessagePage(ctx context.Context, conversationID string, before int64, limit, bytes int) (page []MessageView, more bool, err error) {
	if err = validView(limit, bytes); err != nil {
		return nil, false, err
	}
	if err = conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, false, err
	}
	if before <= 0 {
		before = 1<<63 - 1
	}
	args := append(clipArgs(bytes), conversationID, before, limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageViewColumns+` FROM messages WHERE conversation_id=? AND id<? ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, false, fmt.Errorf("read message page: %w", err)
	}
	page, err = scanMessageViews(rows, bytes)
	if err != nil {
		return nil, false, fmt.Errorf("read message page: %w", err)
	}
	if len(page) > limit {
		page, more = page[:limit], true
	}
	for left, right := 0, len(page)-1; left < right; left, right = left+1, right-1 {
		page[left], page[right] = page[right], page[left]
	}
	return page, more, nil
}

// MessagesAfter returns up to limit rows with ID > after in chronological
// order; more reports that newer rows remain.
func (s *Store) MessagesAfter(ctx context.Context, conversationID string, after int64, limit, bytes int) (page []MessageView, more bool, err error) {
	if err = validView(limit, bytes); err != nil {
		return nil, false, err
	}
	if err = conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, false, err
	}
	args := append(clipArgs(bytes), conversationID, after, limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageViewColumns+` FROM messages WHERE conversation_id=? AND id>? ORDER BY id LIMIT ?`, args...)
	if err != nil {
		return nil, false, fmt.Errorf("read messages after: %w", err)
	}
	page, err = scanMessageViews(rows, bytes)
	if err != nil {
		return nil, false, fmt.Errorf("read messages after: %w", err)
	}
	if len(page) > limit {
		page, more = page[:limit], true
	}
	return page, more, nil
}

// MessageViews returns the rows of a conversation with the given IDs, at
// most MaxViewPage, in ID order; missing IDs are left out.
func (s *Store) MessageViews(ctx context.Context, conversationID string, ids []int64, bytes int) ([]MessageView, error) {
	if err := validView(max(len(ids), 1), bytes); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []MessageView{}, nil
	}
	args := append(clipArgs(bytes), conversationID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageViewColumns+` FROM messages WHERE conversation_id=? AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`) ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read message views: %w", err)
	}
	views, err := scanMessageViews(rows, bytes)
	if err != nil {
		return nil, fmt.Errorf("read message views: %w", err)
	}
	return views, nil
}

// MessageImage returns the claimed MIME type and base64 data of one stored
// image of a conversation's message. A missing message or index is ErrNotFound.
func (s *Store) MessageImage(ctx context.Context, conversationID string, id int64, index int) (mime, data string, err error) {
	path := fmt.Sprintf("$[%d]", index)
	var m, d sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT json_extract(images,?||'.mimeType'),json_extract(images,?||'.data') FROM messages
WHERE conversation_id=? AND id=? AND json_valid(images) AND json_type(images)='array'`, path, path, conversationID, id).Scan(&m, &d)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !d.Valid {
		return "", "", fmt.Errorf("message %d image %d: %w", id, index, ErrNotFound)
	}
	if err != nil {
		return "", "", fmt.Errorf("read message image: %w", err)
	}
	return m.String, d.String, nil
}

// MessageFile returns attachment index of a conversation's message when it is
// a file rather than an inline image: attachments number the inline images
// first, then the other files in input order. A missing one is ErrNotFound.
func (s *Store) MessageFile(ctx context.Context, conversationID string, id int64, index int) (input.File, error) {
	var raw sql.NullString
	var images int
	err := s.db.QueryRowContext(ctx, `SELECT files,CASE WHEN json_valid(images) AND json_type(images)='array' THEN json_array_length(images) ELSE 0 END FROM messages WHERE conversation_id=? AND id=?`, conversationID, id).Scan(&raw, &images)
	if errors.Is(err, sql.ErrNoRows) {
		return input.File{}, fmt.Errorf("message %d file %d: %w", id, index, ErrNotFound)
	}
	if err != nil {
		return input.File{}, fmt.Errorf("read message file: %w", err)
	}
	var files []input.File
	if raw.Valid && raw.String != "" {
		if err = json.Unmarshal([]byte(raw.String), &files); err != nil {
			return input.File{}, fmt.Errorf("message %d files: %w", id, err)
		}
	}
	index -= images
	for _, f := range files {
		if f.Inline || index < 0 {
			continue
		}
		if index == 0 {
			return f, nil
		}
		index--
	}
	return input.File{}, fmt.Errorf("message %d file: %w", id, ErrNotFound)
}

// ConversationView summarizes one conversation for a list. Run fields are
// empty when the conversation never ran. Times are Unix nanoseconds; zero is unknown.
type ConversationView struct {
	ID            string `json:"id"`
	LastMessageID int64  `json:"lastMessageId"`
	Messages      int    `json:"messages"`
	RunID         string `json:"runId,omitempty"`
	RunStatus     string `json:"runStatus,omitempty"`
	RunStartedNS  int64  `json:"runStartedNs"`
	RunFinishedNS int64  `json:"runFinishedNs"`
	// FirstUserText is at most firstUserChars characters of the first user row.
	// For an archive it is the first user row, else the first row, without
	// the provenance line.
	FirstUserText string `json:"firstUserText,omitempty"`
	// Title is the source title of an archive, empty when it had none.
	Title string `json:"title,omitempty"`
	// LastMessageNS is the time of an archive's newest row.
	LastMessageNS int64 `json:"lastMessageNs,omitempty"`
	// BackgroundSinceNS is the Unix nanosecond timestamp when the conversation
	// entered Background, or zero when not in Background.
	BackgroundSinceNS int64 `json:"backgroundSinceNs,omitempty"`
	// BackgroundClearedNS is the Unix nanosecond timestamp when the conversation
	// last left Background, or zero if it never did.
	BackgroundClearedNS int64 `json:"backgroundClearedNs,omitempty"`
	// Background is derived from BackgroundSinceNS > 0.
	Background bool `json:"background,omitempty"`
	// PinOrder is the place among the pinned conversations, or zero when not pinned.
	PinOrder int64 `json:"pinOrder,omitempty"`
}

const firstUserChars = 200

// ConversationViews lists every conversation except archives, most recently
// started run first, then newest created. It reads only per-conversation aggregates.
func (s *Store) ConversationViews(ctx context.Context) ([]ConversationView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,
    COALESCE((SELECT MAX(m.id) FROM messages m WHERE m.conversation_id=c.id),0),
    (SELECT COUNT(*) FROM messages m WHERE m.conversation_id=c.id),
    COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(r.started_ns,0),COALESCE(r.finished_ns,0),`+firstUserColumn+`,
    COALESCE(c.background_since,0),COALESCE(c.background_cleared_ns,0),COALESCE(c.pin_order,0)
FROM conversations c
LEFT JOIN runs r ON r.rowid=(SELECT MAX(x.rowid) FROM runs x WHERE x.conversation_id=c.id)
WHERE substr(c.id,1,?)<>?
ORDER BY COALESCE(r.started_ns,0) DESC, c.rowid DESC`, firstUserChars, len(archivePrefix), archivePrefix)
	if err != nil {
		return nil, fmt.Errorf("list conversation views: %w", err)
	}
	defer rows.Close()
	out := []ConversationView{}
	for rows.Next() {
		var v ConversationView
		if err := rows.Scan(&v.ID, &v.LastMessageID, &v.Messages, &v.RunID, &v.RunStatus, &v.RunStartedNS, &v.RunFinishedNS, &v.FirstUserText, &v.BackgroundSinceNS, &v.BackgroundClearedNS, &v.PinOrder); err != nil {
			return nil, fmt.Errorf("list conversation views: %w", err)
		}
		v.Background = v.BackgroundSinceNS > 0
		out = append(out, v)
	}
	return out, rows.Err()
}

// ConversationView returns one conversation summary.
func (s *Store) ConversationView(ctx context.Context, id string) (ConversationView, error) {
	if IsArchive(id) {
		views, err := s.archiveViews(ctx, "c.id=?", id)
		if err == nil && len(views) == 0 {
			err = fmt.Errorf("conversation %q: %w", id, ErrNotFound)
		}
		if err != nil {
			return ConversationView{}, err
		}
		return views[0], nil
	}
	v := ConversationView{ID: id}
	err := s.db.QueryRowContext(ctx, `SELECT
    COALESCE((SELECT MAX(m.id) FROM messages m WHERE m.conversation_id=c.id),0),
    (SELECT COUNT(*) FROM messages m WHERE m.conversation_id=c.id),
    COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(r.started_ns,0),COALESCE(r.finished_ns,0),`+firstUserColumn+`,
    COALESCE(c.background_since,0),COALESCE(c.background_cleared_ns,0),COALESCE(c.pin_order,0)
FROM conversations c
LEFT JOIN runs r ON r.rowid=(SELECT MAX(x.rowid) FROM runs x WHERE x.conversation_id=c.id)
WHERE c.id=?`, firstUserChars, id).Scan(&v.LastMessageID, &v.Messages, &v.RunID, &v.RunStatus, &v.RunStartedNS, &v.RunFinishedNS, &v.FirstUserText, &v.BackgroundSinceNS, &v.BackgroundClearedNS, &v.PinOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationView{}, fmt.Errorf("conversation %q: %w", id, ErrNotFound)
	}
	v.Background = v.BackgroundSinceNS > 0
	return v, err
}

// ArchiveViews pages the archive conversations, newest last row first.
func (s *Store) ArchiveViews(ctx context.Context, offset, limit int) ([]ConversationView, error) {
	return s.archiveViews(ctx, "substr(c.id,1,?)=? ORDER BY 4 DESC, c.id LIMIT ? OFFSET ?", len(archivePrefix), archivePrefix, limit, offset)
}

func (s *Store) archiveViews(ctx context.Context, where string, args ...any) ([]ConversationView, error) {
	body := archiveBody("m.text")
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,
    COALESCE((SELECT MAX(m.id) FROM messages m WHERE m.conversation_id=c.id),0),
    (SELECT COUNT(*) FROM messages m WHERE m.conversation_id=c.id),
    COALESCE((SELECT m.created_ns FROM messages m WHERE m.conversation_id=c.id ORDER BY m.id DESC LIMIT 1),0),
    COALESCE((SELECT json_extract(m.source,'$.name') FROM messages m WHERE m.conversation_id=c.id ORDER BY m.id LIMIT 1),''),
    COALESCE((SELECT substr(`+body+`,1,?) FROM messages m WHERE m.conversation_id=c.id AND m.role='user' ORDER BY m.id LIMIT 1),
        (SELECT substr(`+body+`,1,?) FROM messages m WHERE m.conversation_id=c.id ORDER BY m.id LIMIT 1),'')
FROM conversations c
WHERE `+where, append([]any{firstUserChars, firstUserChars}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("list archive views: %w", err)
	}
	defer rows.Close()
	out := []ConversationView{}
	for rows.Next() {
		var v ConversationView
		if err := rows.Scan(&v.ID, &v.LastMessageID, &v.Messages, &v.LastMessageNS, &v.Title, &v.FirstUserText); err != nil {
			return nil, fmt.Errorf("list archive views: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

var firstUserColumn = `COALESCE((SELECT substr(m.text,1,?) FROM messages m WHERE m.conversation_id=c.id AND m.role='user' ORDER BY m.id LIMIT 1),'')`

// RunConversation returns the conversation that owns a run.
func (s *Store) RunConversation(ctx context.Context, runID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM runs WHERE id=?`, runID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("run %q: %w", runID, ErrNotFound)
	}
	return id, err
}
