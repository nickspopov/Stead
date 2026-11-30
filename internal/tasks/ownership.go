package tasks

import (
	"context"
	"errors"
)

// AgentJobs is intentionally separate from host-wide Jobs. User-created
// heartbeats are never visible or writable through the model API.
func (s *Service) AgentJobs(ctx context.Context, conversation string) ([]Job, error) {
	jobs, err := s.Jobs(ctx)
	if err != nil {
		return nil, err
	}
	out := []Job{}
	for _, job := range jobs {
		if job.ConversationID == conversation && job.Source == "agent" {
			out = append(out, job)
		}
	}
	return out, nil
}
func (s *Service) AuthorizeJob(ctx context.Context, conversation, jobID string) error {
	var allowed int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE id=? AND conversation_id=? AND source='agent'`, jobID, conversation).Scan(&allowed); err != nil {
		return err
	}
	if allowed == 0 {
		return errors.New("tasks: unknown or non-agent-owned schedule")
	}
	return nil
}
func (s *Service) AuthorizeOccurrence(ctx context.Context, conversation, occurrenceID string) error {
	var allowed int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work w JOIN jobs j ON j.id=w.job_id WHERE w.id=? AND j.conversation_id=? AND j.source='agent'`, occurrenceID, conversation).Scan(&allowed); err != nil {
		return err
	}
	if allowed == 0 {
		return errors.New("tasks: unknown or non-agent-owned occurrence")
	}
	return nil
}
