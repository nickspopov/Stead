package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) resident(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := s.Engine.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		e := apiError(http.StatusNotFound, localapi.CodeNotFound, "no Resident in this profile")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNoResident}
		return e
	}
	if err != nil {
		return err
	}
	state, err := s.Engine.Store.Resident(ctx, id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.Resident{ID: id, Mode: state.Mode, Epoch: state.Epoch})
}
