package apiserver

import (
	"errors"
	"net/http"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) residentHeartbeat(w http.ResponseWriter, r *http.Request) error {
	var req localapi.ResidentHeartbeatRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if !req.Confirm {
		return invalid("confirm must be true: every heartbeat is a model turn")
	}
	if req.IntervalSeconds < localapi.ResidentHeartbeatMinSeconds || req.IntervalSeconds > localapi.ResidentHeartbeatMaxSeconds {
		return invalid("interval_seconds must be between 60 and 604800")
	}
	jobID, err := s.Host.ScheduleResidentHeartbeat(r.Context(), host.ResidentHeartbeatRequest{RequestID: req.RequestID, ID: req.ID, Epoch: req.Epoch,
		Name: req.Name, Prompt: req.Prompt, Interval: time.Duration(req.IntervalSeconds) * time.Second})
	switch {
	case errors.Is(err, store.ErrNotFound):
		e := apiError(http.StatusNotFound, localapi.CodeNotFound, "no Resident in this profile")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNoResident}
		return e
	case errors.Is(err, host.ErrStaleResident):
		return apiError(http.StatusConflict, localapi.CodeStaleTarget, err.Error())
	case err != nil:
		return hostError(err)
	}
	return writeJSON(w, http.StatusOK, localapi.ResidentHeartbeatReply{JobID: jobID})
}
