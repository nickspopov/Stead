package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

const messageColumns = `id,role,text,tool_call_id,tool_name,arguments,provider_data,images,audio,source`

func scanMessage(row interface{ Scan(...any) error }, extra ...any) (Message, error) {
	var m Message
	var providerData, images, audio []byte
	var source string
	if err := row.Scan(append([]any{&m.ID, &m.Role, &m.Text, &m.ToolCallID, &m.ToolName, &m.Arguments, &providerData, &images, &audio, &source}, extra...)...); err != nil {
		return Message{}, err
	}
	if source != "" {
		if err := json.Unmarshal([]byte(source), &m.Source); err != nil {
			return Message{}, fmt.Errorf("message %d source: %w", m.ID, err)
		}
	}
	m.ProviderData = json.RawMessage(providerData)
	m.Images = json.RawMessage(images)
	m.Audio = json.RawMessage(audio)
	return m, nil
}

// MessagesFrom reads the messages of a conversation with ID first or later,
// in order, through the conversation/ID index.
func (s *Store) MessagesFrom(ctx context.Context, conversationID string, first int64) ([]Message, error) {
	return s.messagesFrom(ctx, conversationID, first, math.MaxInt64, false, nil)
}

// TimedMessagesFrom is MessagesFrom with each row's CreatedNS, which is 0 for
// rows stored before it was recorded.
func (s *Store) TimedMessagesFrom(ctx context.Context, conversationID string, first int64) ([]Message, error) {
	return s.messagesFrom(ctx, conversationID, first, math.MaxInt64, true, nil)
}

func (s *Store) messagesFrom(ctx context.Context, conversationID string, first, last int64, timed bool, without []int64) ([]Message, error) {
	columns := messageColumns
	args := []any{conversationID, first, last}
	if len(without) > 0 {
		ids, err := json.Marshal(without)
		if err != nil {
			return nil, err
		}
		columns = strings.Replace(columns, "images,audio", "CASE WHEN id IN (SELECT value FROM json_each(?4)) THEN NULL ELSE images END,CASE WHEN id IN (SELECT value FROM json_each(?4)) THEN NULL ELSE audio END", 1)
		args = append(args, string(ids))
	}
	if timed {
		columns += ",COALESCE(created_ns,0)"
	}
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM messages WHERE conversation_id = ?1 AND id >= ?2 AND id <= ?3 ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var created int64
		var extra []any
		if timed {
			extra = []any{&created}
		}
		m, err := scanMessage(rows, extra...)
		m.CreatedNS = created
		if err != nil {
			return nil, fmt.Errorf("read messages: %w", err)
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	rows.Close()
	for i := range messages {
		if err := s.resolveReply(ctx, conversationID, &messages[i]); err != nil {
			return nil, fmt.Errorf("read messages: %w", err)
		}
	}
	return messages, nil
}

// resolveReply sets m.Reply from an owner row's Source.ReplyTo.
func (s *Store) resolveReply(ctx context.Context, conversationID string, m *Message) error {
	if m.Role != "user" || m.Source.ReplyTo == "" {
		return nil
	}
	target, err := replyTarget(ctx, s.db, conversationID, m.Source.ReplyTo)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err == nil {
		m.Reply = &target
	}
	return err
}

// ConversationMessage reads one message of a conversation.
func (s *Store) ConversationMessage(ctx context.Context, conversationID string, id int64) (Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE conversation_id = ? AND id = ?`, conversationID, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("message %d in conversation %q: %w", id, conversationID, ErrNotFound)
	}
	if err == nil {
		err = s.resolveReply(ctx, conversationID, &m)
	}
	if err != nil {
		return Message{}, fmt.Errorf("read message: %w", err)
	}
	return m, nil
}

// NextMessageIDs returns, for each ID in after, the conversation's first
// message with a greater ID, or 0 when there is none. Each is one probe of
// the conversation/ID index.
func (s *Store) NextMessageIDs(ctx context.Context, conversationID string, after []int64) ([]int64, error) {
	next := make([]int64, len(after))
	for i, id := range after {
		err := s.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE conversation_id = ? AND id > ? ORDER BY id LIMIT 1`, conversationID, id).Scan(&next[i])
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("next message: %w", err)
		}
	}
	return next, nil
}

// MessageTimes returns the CreatedNS of those of the conversation's messages
// ids that have one, by point lookups.
func (s *Store) MessageTimes(ctx context.Context, conversationID string, ids []int64) (map[int64]int64, error) {
	times := make(map[int64]int64, len(ids))
	for _, id := range ids {
		var created int64
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(created_ns,0) FROM messages WHERE conversation_id = ? AND id = ?`, conversationID, id).Scan(&created)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("message time: %w", err)
		}
		if created > 0 {
			times[id] = created
		}
	}
	return times, nil
}
