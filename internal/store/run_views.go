package store

import (
	"context"
	"fmt"
	"strings"
)

// RunSummary is one runs row. Zero times are unknown.
type RunSummary struct {
	ID             string
	Status         string
	StartedNS      int64
	FinishedNS     int64
	FinalMessageID int64
	// Failure is the Failure label of a failed run and Model the provider/model
	// of its last model call; "" when not recorded.
	Failure, Model string
}

// RunSummaries returns the conversation's runs among ids, oldest first.
// Unknown ids and runs of other conversations are omitted.
func (s *Store) RunSummaries(ctx context.Context, conversationID string, ids []string) ([]RunSummary, error) {
	out := []RunSummary{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{len(FailurePrefix), FailurePrefix, conversationID}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,status,COALESCE(started_ns,0),COALESCE(finished_ns,0),COALESCE(final_message_id,0),
    CASE status WHEN 'failed' THEN COALESCE((SELECT detail FROM run_events e WHERE e.run_id=runs.id AND kind='host' AND substr(detail,1,?)=? ORDER BY e.id DESC LIMIT 1),'') ELSE '' END,
    CASE status WHEN 'failed' THEN COALESCE((SELECT detail FROM run_events e WHERE e.run_id=runs.id AND kind='model' ORDER BY e.id DESC LIMIT 1),'') ELSE '' END
FROM runs WHERE conversation_id=? AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`) ORDER BY rowid`, args...)
	if err != nil {
		return nil, fmt.Errorf("read run summaries: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r RunSummary
		if err := rows.Scan(&r.ID, &r.Status, &r.StartedNS, &r.FinishedNS, &r.FinalMessageID, &r.Failure, &r.Model); err != nil {
			return nil, fmt.Errorf("read run summaries: %w", err)
		}
		if r.Failure = strings.TrimPrefix(r.Failure, FailurePrefix); !KnownFailure(r.Failure) {
			r.Failure = ""
		}
		// "provider/model[→served] …"; the rest of a detail can hold error text.
		r.Model, _, _ = strings.Cut(r.Model, " ")
		r.Model, _, _ = strings.Cut(r.Model, "→")
		out = append(out, r)
	}
	return out, rows.Err()
}
