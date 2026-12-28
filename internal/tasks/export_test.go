package tasks

import (
	"context"
	"database/sql"
)

// Single steps of the scheduler and a worker, for tests with the real engine,
// which only an external test package can import.

func (s *Service) DB() *sql.DB { return s.db }

func (s *Service) ReconcileSteering(ctx context.Context) error {
	return s.reconcileSteering(ctx, false)
}

func (s *Service) NotifyParents(ctx context.Context) error { return s.notifyParents(ctx) }

// Unsettled counts the ended turns that wait for retryUnsettled.
func (s *Service) Unsettled() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.unsettled) }

// Claim claims the next work; run executes it as a worker with that ctx does.
func (s *Service) Claim(ctx context.Context) (run func(context.Context), err error) {
	w, err := s.claim(ctx)
	return func(ctx context.Context) { s.execute(ctx, w) }, err
}
