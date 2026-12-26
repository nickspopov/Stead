package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) ownerInstructions(w http.ResponseWriter, r *http.Request) error {
	inst, err := s.Engine.OwnerInstructions(r.Context())
	if err != nil {
		if errors.Is(err, store.ErrOwnerInstructionsUnreadable) {
			return apiError(http.StatusInternalServerError, "internal", "owner instructions are unreadable")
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
	inst, err := s.Engine.SetOwnerInstructions(r.Context(), req.Revision, req.Text)
	switch {
	case errors.Is(err, store.ErrOwnerInstructionsConflict):
		return apiError(http.StatusConflict, localapi.CodeConflict, "owner instructions changed elsewhere")
	case errors.Is(err, store.ErrInvalidState):
		return invalid("%v", err)
	case errors.Is(err, store.ErrOwnerInstructionsUnreadable):
		return apiError(http.StatusInternalServerError, "internal", "owner instructions are unreadable")
	case err != nil:
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.OwnerInstructionsView{
		Text:     inst.Text,
		Revision: inst.Revision,
		MaxChars: store.MaxOwnerInstructionsRunes,
	})
}
