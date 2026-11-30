package store

import (
	"context"
	"database/sql"
	"errors"
)

// ToolActivity counts durable completed Python tool results, not individual host
// callbacks. It reads metadata only and never materializes transcript bodies.
func (s *Store) ToolActivity(ctx context.Context, id string) (count int, lastTool string, err error) {
	var exists int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM conversations WHERE id=?`, id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE((SELECT tool_name FROM messages WHERE conversation_id=? AND role='tool' ORDER BY id DESC LIMIT 1),'') FROM messages WHERE conversation_id=? AND role='tool'`, id, id).Scan(&count, &lastTool)
	return
}
