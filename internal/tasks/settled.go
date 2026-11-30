package tasks

import "context"

// HasUnsettledChildren reports whether any descendant agent of conversation has
// active work, or finished work whose parent notice is not yet admitted. Such
// work will wake the conversation later through the parent-notification path.
func (s *Service) HasUnsettledChildren(ctx context.Context, conversation string) (bool, error) {
	var unsettled bool
	err := s.db.QueryRowContext(ctx, `WITH RECURSIVE descendants(id) AS (SELECT id FROM agents WHERE parent_id=? AND status NOT IN ('cancelled','deleted') UNION ALL SELECT a.id FROM agents a JOIN descendants d ON a.parent_id=d.id WHERE a.status NOT IN ('cancelled','deleted'))
 SELECT EXISTS (SELECT 1 FROM work w JOIN descendants d ON w.conversation_id=d.id WHERE w.status IN ('pending','running','cancelling','receipt_unknown','awaiting_response') OR (w.notify_parent<>0 AND w.notified=0 AND w.status IN ('completed','failed','interrupted')))`, conversation).Scan(&unsettled)
	return unsettled, err
}

// HasPendingInput reports admitted input for conversation that has not been answered yet.
func (s *Service) HasPendingInput(ctx context.Context, conversation string) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM work WHERE conversation_id=? AND status IN ('pending','awaiting_response'))`, conversation).Scan(&pending)
	return pending, err
}
