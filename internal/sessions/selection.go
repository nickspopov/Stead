package sessions

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// SetSelection replaces an active root's provider/model/thinking. The caller
// binds and validates the selection against the provider catalog first. The
// Resident keeps a provider from residentProviders and changes only while On.
func (s *Service) SetSelection(ctx context.Context, id string, selection Selection) (Session, error) {
	if !validSelection(selection) {
		return Session{}, errors.New("sessions: invalid selection")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(ctx)
	if err != nil {
		return Session{}, err
	}
	i, err := s.find(ctx, &c, id)
	if err != nil {
		return Session{}, err
	}
	switch c.Sessions[i].Status {
	case "deleted":
		return Session{}, ErrDeleted
	case "deleting":
		return Session{}, ErrDeleting
	}
	if !residentProviders[selection.Provider] {
		if resident, err := s.isResident(ctx, id); err != nil {
			return Session{}, err
		} else if resident {
			return Session{}, fmt.Errorf("provider %q: %w", selection.Provider, ErrResident)
		}
	}
	item := &c.Sessions[i]
	item.Provider, item.Model, item.Thinking, item.UpdatedAt = selection.Provider, selection.Model, selection.Thinking, time.Now().UTC()
	raw, err := s.encode(ctx, c)
	if err != nil {
		return Session{}, err
	}
	if err = s.config.Store.PutSessionState(ctx, id, CatalogKey, raw); err != nil {
		return Session{}, err
	}
	return *item, nil
}
