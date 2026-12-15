package store

import (
	"context"
	"database/sql"
	"fmt"
)

// pending_tools holds, per conversation, each tool call ID whose latest
// history row is an assistant call rather than a tool result. Triggers keep it
// in the transaction of every message insert, whichever binary writes the row,
// so reading it never scans history. message_id is the first call row since
// the ID was last resolved and orders repairs.
const pendingToolsSchema = `
CREATE TABLE pending_tools (
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    tool_call_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    PRIMARY KEY (conversation_id, tool_call_id)
);
CREATE TRIGGER pending_tools_call AFTER INSERT ON messages
WHEN NEW.role='assistant' AND NEW.tool_call_id<>'' BEGIN
    INSERT INTO pending_tools(conversation_id,tool_call_id,tool_name,message_id) VALUES (NEW.conversation_id,NEW.tool_call_id,NEW.tool_name,NEW.id)
    ON CONFLICT(conversation_id,tool_call_id) DO UPDATE SET tool_name=excluded.tool_name;
END;
CREATE TRIGGER pending_tools_result AFTER INSERT ON messages
WHEN NEW.role='tool' AND NEW.tool_call_id<>'' BEGIN
    DELETE FROM pending_tools WHERE conversation_id=NEW.conversation_id AND tool_call_id=NEW.tool_call_id;
END;`

// ensurePendingTools creates the table and its triggers once and fills it
// from existing history with the same rules, in the store's opening transaction.
func ensurePendingTools(tx *sql.Tx) error {
	var exists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='pending_tools'").Scan(&exists); err != nil || exists != 0 {
		return err
	}
	if _, err := tx.Exec(pendingToolsSchema); err != nil {
		return err
	}
	rows, err := tx.Query("SELECT conversation_id,id,role,tool_call_id,tool_name FROM messages WHERE tool_call_id<>'' AND role IN ('assistant','tool') ORDER BY id")
	if err != nil {
		return err
	}
	type key struct{ conversation, call string }
	type call struct {
		name string
		id   int64
	}
	pending := map[key]call{}
	for rows.Next() {
		var k key
		var id int64
		var role, name string
		if err = rows.Scan(&k.conversation, &id, &role, &k.call, &name); err != nil {
			rows.Close()
			return err
		}
		if role == "tool" {
			delete(pending, k)
		} else if c, ok := pending[k]; ok {
			pending[k] = call{name, c.id}
		} else {
			pending[k] = call{name, id}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for k, c := range pending {
		if _, err = tx.Exec("INSERT INTO pending_tools(conversation_id,tool_call_id,tool_name,message_id) VALUES (?,?,?,?)", k.conversation, k.call, c.name, c.id); err != nil {
			return err
		}
	}
	return nil
}

// PendingToolCalls returns the conversation's tool calls without a durable
// result, as call rows (ID, ToolCallID, ToolName) in call order.
func (s *Store) PendingToolCalls(ctx context.Context, conversationID string) ([]Message, error) {
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, fmt.Errorf("read pending tools: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT message_id,tool_call_id,tool_name FROM pending_tools WHERE conversation_id=? ORDER BY message_id", conversationID)
	if err != nil {
		return nil, fmt.Errorf("read pending tools: %w", err)
	}
	defer rows.Close()
	var calls []Message
	for rows.Next() {
		m := Message{Role: "assistant"}
		if err = rows.Scan(&m.ID, &m.ToolCallID, &m.ToolName); err != nil {
			return nil, fmt.Errorf("read pending tools: %w", err)
		}
		calls = append(calls, m)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("read pending tools: %w", err)
	}
	return calls, nil
}
