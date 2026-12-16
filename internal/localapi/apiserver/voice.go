package apiserver

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) voiceRoutes() map[string]handler {
	return map[string]handler{
		"POST /conversations/{id}/voice": s.appendVoice,
		"GET /conversations/{id}/voice":  s.voiceHistory,

		"GET /conversations/{id}/voice/preview": s.residentVoicePreview,
	}
}

// voiceRoot admits a root conversation; subagent conversations have no calls.
func (s *server) voiceRoot(r *http.Request) (string, error) {
	conversation := r.PathValue("id")
	origin, err := s.origin(r.Context(), conversation)
	if err != nil {
		return "", err
	}
	if origin != host.OriginLocal {
		return "", apiError(http.StatusForbidden, localapi.CodeReadOnly, "voice calls belong to local root conversations")
	}
	return conversation, nil
}

func (s *server) appendVoice(w http.ResponseWriter, r *http.Request) error {
	conversation, err := s.voiceRoot(r)
	if err != nil {
		return err
	}
	var req localapi.VoiceAppend
	if err = decodeStrict(r.Body, &req); err != nil {
		return err
	}
	if err = s.Engine.RequireSessionAdmission(r.Context(), conversation); err != nil {
		return apiError(http.StatusForbidden, localapi.CodeReadOnly, err.Error())
	}
	frames := make([]store.VoiceFrame, len(req.Frames))
	for i, f := range req.Frames {
		frames[i] = store.VoiceFrame(f)
	}
	appended, err := s.Engine.Store.AppendVoice(r.Context(), conversation, req.CallID, req.Seq, frames, req.Epoch)
	switch {
	case errors.Is(err, store.ErrResidentNotOn):
		return residentVoiceOff()
	case errors.Is(err, store.ErrVoiceInvalid):
		return invalid("%s", err.Error())
	case errors.Is(err, store.ErrInvalidState):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	case errors.Is(err, store.ErrVoiceFull):
		return apiError(http.StatusRequestEntityTooLarge, localapi.CodeTooLarge, err.Error())
	case errors.Is(err, store.ErrNotFound):
		return notFound("conversation")
	case err != nil:
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.VoiceAppended{Appended: appended})
}

func (s *server) voiceHistory(w http.ResponseWriter, r *http.Request) error {
	conversation, err := s.voiceRoot(r)
	if err != nil {
		return err
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		if before, err = strconv.ParseInt(raw, 10, 64); err != nil || before < 0 {
			return invalid("before must be a non-negative integer")
		}
	}
	calls, next, err := s.Engine.Store.VoiceCalls(r.Context(), conversation, before)
	if err != nil {
		return err
	}
	page := localapi.VoicePage{Calls: make([]localapi.VoiceCall, len(calls)), Next: next}
	for i, call := range calls {
		page.Calls[i] = localapi.VoiceCall{ID: call.ID, StartedAt: time.Unix(0, call.StartedNS).UTC().Format(time.RFC3339Nano), Text: call.Text}
		if call.Frames != nil {
			page.Calls[i].Frames = make([]localapi.VoiceFrame, len(call.Frames))
			for j, f := range call.Frames {
				page.Calls[i].Frames[j] = localapi.VoiceFrame(f)
			}
		}
	}
	return writeJSON(w, http.StatusOK, page)
}
