package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func damagedInstructionsError() error {
	e := apiError(http.StatusInternalServerError, "internal", "owner instructions are unreadable")
	e.Body.Details = map[string]string{"reason": localapi.ReasonDamaged}
	return e
}

func (s *server) ownerInstructions(w http.ResponseWriter, r *http.Request) error {
	inst, err := s.Engine.OwnerInstructions(r.Context())
	if err != nil {
		if errors.Is(err, store.ErrOwnerInstructionsUnreadable) {
			return damagedInstructionsError()
		}
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.OwnerInstructionsView{
		Text:     inst.Text,
		Revision: inst.Revision,
		MaxChars: store.MaxOwnerInstructionsRunes,
	})
}

func (s *server) saveOwnerInstructions(w http.ResponseWriter, r *http.Request) error {
	var req localapi.OwnerInstructionsRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		return err
	}
	var inst store.OwnerInstructions
	var err error
	if req.ReplaceDamaged {
		inst, err = s.Engine.ReplaceDamagedOwnerInstructions(r.Context(), req.Text)
	} else {
		inst, err = s.Engine.SetOwnerInstructions(r.Context(), req.Revision, req.Text)
	}
	switch {
	case errors.Is(err, store.ErrOwnerInstructionsConflict):
		return apiError(http.StatusConflict, localapi.CodeConflict, "owner instructions changed elsewhere")
	case errors.Is(err, store.ErrInvalidState):
		return invalid("%v", err)
	case errors.Is(err, store.ErrOwnerInstructionsUnreadable):
		return damagedInstructionsError()
	case err != nil:
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.OwnerInstructionsView{
		Text:     inst.Text,
		Revision: inst.Revision,
		MaxChars: store.MaxOwnerInstructionsRunes,
	})
}
