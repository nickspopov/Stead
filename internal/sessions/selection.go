package sessions

import (
	"context"
	"errors"
	"time"
)

// SetSelection replaces an active root's provider/model/thinking. The caller
// binds and validates the selection against the provider catalog first.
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
	i, err := find(c, id)
	if err != nil {
		return Session{}, err
	}
	switch c.Sessions[i].Status {
	case "deleted":
		return Session{}, ErrDeleted
	case "deleting":
		return Session{}, ErrDeleting
	}
	item := &c.Sessions[i]
	item.Provider, item.Model, item.Thinking, item.UpdatedAt = selection.Provider, selection.Model, selection.Thinking, time.Now().UTC()
	raw, err := encode(c)
	if err != nil {
		return Session{}, err
	}
	if err = s.config.Store.PutState(ctx, CatalogKey, raw); err != nil {
		return Session{}, err
	}
	return *item, nil
}
