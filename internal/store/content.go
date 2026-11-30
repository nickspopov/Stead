package store

import (
	"context"
	"fmt"
	"math"
)

// MessageViewFull returns one row of a conversation with every view field
// unclipped, for paged full-content reads. Missing rows are ErrNotFound.
func (s *Store) MessageViewFull(ctx context.Context, conversationID string, id int64) (MessageView, error) {
	args := append(clipArgs(math.MaxInt32), conversationID, id)
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageViewColumns+` FROM messages WHERE conversation_id=? AND id=?`, args...)
	if err != nil {
		return MessageView{}, fmt.Errorf("read message: %w", err)
	}
	views, err := scanMessageViews(rows, math.MaxInt32)
	if err != nil {
		return MessageView{}, fmt.Errorf("read message: %w", err)
	}
	if len(views) == 0 {
		return MessageView{}, fmt.Errorf("message %d: %w", id, ErrNotFound)
	}
	return views[0], nil
}
