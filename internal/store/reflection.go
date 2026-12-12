package store

import (
	"context"
	"fmt"
	"strings"
)

// ReflectionHostDetails returns the details of host events whose first word
// is one of methods, from finished runs of a conversation whose messages all
// lie in first..through. A run with any message outside that window, or still
// running, contributes nothing.
func (s *Store) ReflectionHostDetails(ctx context.Context, conversationID string, first, through int64, methods []string) ([]string, error) {
	if len(methods) == 0 {
		return nil, nil
	}
	args := []any{conversationID, conversationID, first, through, first, through, conversationID}
	prefixes := make([]string, len(methods))
	for i, method := range methods {
		prefixes[i] = "substr(e.detail,1,?)=?"
		args = append(args, len(method)+1, method+" ")
	}
	rows, err := s.db.QueryContext(ctx, `WITH eligible AS (
    SELECT m.run_id FROM messages m JOIN runs r ON r.id=m.run_id
    WHERE m.conversation_id=? AND r.status<>'running'
      AND m.run_id IN (SELECT run_id FROM messages WHERE conversation_id=? AND id BETWEEN ? AND ? AND run_id<>'')
    GROUP BY m.run_id HAVING MIN(m.id)>=? AND MAX(m.id)<=?)
SELECT e.detail FROM run_events e JOIN eligible ON eligible.run_id=e.run_id
WHERE e.conversation_id=? AND e.kind='host' AND (`+strings.Join(prefixes, " OR ")+`) ORDER BY e.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read reflection host events: %w", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			return nil, fmt.Errorf("read reflection host events: %w", err)
		}
		details = append(details, detail)
	}
	return details, rows.Err()
}
