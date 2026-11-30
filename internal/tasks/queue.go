package tasks

import (
	"context"
	"database/sql"
	"errors"
)

// QueueCounts reports admitted work for a conversation that has not started,
// split by delivery mode. It is a read-only observation for owner views.
func (s *Service) QueueCounts(ctx context.Context, conversation string) (pending, steerPending int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(CASE WHEN delivery_mode='steer' THEN 1 END) FROM work WHERE conversation_id=? AND status IN ('pending','receipt_unknown')`, conversation).Scan(&pending, &steerPending)
	return pending, steerPending, err
}

// QueuedWork is one admitted, not yet started work row.
type QueuedWork struct {
	ID        string
	Mode      string
	Prompt    string
	CreatedNS int64
}

// QueueItems lists the rows QueueCounts counts, oldest first.
func (s *Service) QueueItems(ctx context.Context, conversation string) ([]QueuedWork, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,delivery_mode,prompt,created_ns FROM work WHERE conversation_id=? AND status IN ('pending','receipt_unknown') ORDER BY created_ns,id`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []QueuedWork{}
	for rows.Next() {
		var item QueuedWork
		if err = rows.Scan(&item.ID, &item.Mode, &item.Prompt, &item.CreatedNS); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// AdmissionByKey finds a host-owned event (Enqueue) by its dedup key, so a
// caller can resolve an admission whose acknowledgement was lost.
func (s *Service) AdmissionByKey(ctx context.Context, conversation, dedupKey string) (Admission, bool, error) {
	a := Admission{RecipientID: conversation}
	err := s.db.QueryRowContext(ctx, `SELECT id,status,result,error FROM work WHERE sender_id='' AND conversation_id=? AND dedup_key=?`, conversation, dedupKey).Scan(&a.ID, &a.Status, &a.Result, &a.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return Admission{}, false, nil
	}
	return a, err == nil, err
}
