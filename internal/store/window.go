package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const messageColumns = `id,role,text,tool_call_id,tool_name,arguments,provider_data,images,audio,source`

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var providerData, images, audio []byte
	var source string
	if err := row.Scan(&m.ID, &m.Role, &m.Text, &m.ToolCallID, &m.ToolName, &m.Arguments, &providerData, &images, &audio, &source); err != nil {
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
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE conversation_id = ? AND id >= ? ORDER BY id`, conversationID, first)
	if err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("read messages: %w", err)
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	return messages, nil
}

// ConversationMessage reads one message of a conversation.
func (s *Store) ConversationMessage(ctx context.Context, conversationID string, id int64) (Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE conversation_id = ? AND id = ?`, conversationID, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("message %d in conversation %q: %w", id, conversationID, ErrNotFound)
	}
	if err != nil {
		return Message{}, fmt.Errorf("read message: %w", err)
	}
	return m, nil
}
