package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) resident(w http.ResponseWriter, r *http.Request) error {
	status, err := s.Engine.ResidentControlStatus(r.Context())
	if err != nil {
		return residentError(err)
	}
	return writeJSON(w, http.StatusOK, residentView(status))
}

func (s *server) residentMode(w http.ResponseWriter, r *http.Request) error {
	var req localapi.ResidentModeRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		return err
	}
	switch {
	case req.ID == "" || req.Epoch < 1:
		return invalid("id and epoch from the latest Resident read are required")
	case req.Mode != store.ResidentOn && req.Mode != store.ResidentOff:
		return invalid("mode must be on or off")
	case !req.Confirm:
		return invalid("confirm must be true")
	}
	// A committed transition must not be cut short by a client that went away.
	ctx := context.WithoutCancel(r.Context())
	status, err := s.Engine.ResidentControl(ctx, engine.ResidentControlRequest{ID: req.ID, Epoch: req.Epoch, Mode: req.Mode, Confirm: req.Confirm})
	if errors.Is(err, store.ErrInvalidState) {
		e := apiError(http.StatusConflict, localapi.CodeStaleTarget, err.Error())
		if current, err := s.Engine.ResidentControlStatus(ctx); err == nil {
			e.Body.Details = map[string]string{"mode": current.Mode, "epoch": strconv.FormatInt(current.Epoch, 10)}
		}
		return e
	}
	if err != nil {
		return residentError(err)
	}
	return writeJSON(w, http.StatusOK, residentView(status))
}

func residentView(status engine.ResidentControlStatus) localapi.Resident {
	return localapi.Resident{ID: status.ID, Mode: status.Mode, Epoch: status.Epoch, Finishing: status.Finishing, Error: status.Error}
}

func residentError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		e := apiError(http.StatusNotFound, localapi.CodeNotFound, "no Resident in this profile")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNoResident}
		return e
	case errors.Is(err, engine.ErrResidentRoutingBackup):
		return apiError(http.StatusServiceUnavailable, localapi.CodeUnavailable, engine.ErrResidentRoutingBackup.Error())
	}
	return err
}
