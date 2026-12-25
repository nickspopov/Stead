package engine

import "context"

// preemptPreparation cancels background preparation holding the gate of s.
func (e *Engine) preemptPreparation(s *session) {
	e.mu.Lock()
	if s.prep {
		s.cancel()
	}
	e.mu.Unlock()
}

// awaitGate takes the gate of s for foreground work. While it waits, a
// finishing run releases the gate instead of handing it to preparation.
func (e *Engine) awaitGate(ctx context.Context, s *session) error {
	e.mu.Lock()
	if s.prep {
		s.cancel()
	}
	s.waiting++
	e.mu.Unlock()
	defer func() { e.mu.Lock(); s.waiting--; e.mu.Unlock() }()
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
