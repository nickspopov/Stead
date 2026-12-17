package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// residentStoreSettings converts explicit wire settings; invalid ones are a
// 400 invalid_request *HTTPError.
func residentStoreSettings(settings localapi.ResidentSettings) (store.ResidentSettings, error) {
	if settings.MergeFanIn == 0 {
		return store.ResidentSettings{}, invalid("settings.mergeFanIn must be set explicitly")
	}
	converted := store.ResidentSettings{
		Slack:     store.ResidentSlack{DM: settings.Slack.DM, Mentions: settings.Slack.Mentions},
		AutoReply: settings.AutoReply, Prompt: settings.Prompt, Agreement: settings.Agreement,
		BudgetTokens: settings.BudgetTokens, TailTokens: settings.TailTokens, SegmentTokens: settings.SegmentTokens,
		FoldTokens: settings.FoldTokens, FoldTargetTokens: settings.FoldTargetTokens, MergeFanIn: settings.MergeFanIn,
		Instructions:      store.ResidentInstructions(settings.Instructions),
		PrewarmDailyLimit: settings.PrewarmDailyLimit, PrewarmMinutes: settings.PrewarmMinutes,
		VoiceInstructions: settings.VoiceInstructions,
	}
	if err := converted.Validate(); err != nil {
		return store.ResidentSettings{}, invalid("%v", err)
	}
	return converted, nil
}

func (s *server) residentSettingsView(view engine.ResidentSettingsView) localapi.ResidentSettingsView {
	settings := view.Settings
	return localapi.ResidentSettingsView{Mode: view.Mode, Epoch: view.Epoch, Revision: view.Revision,
		Settings: localapi.ResidentSettings{
			Slack:     localapi.ResidentSlack{DM: settings.Slack.DM, Mentions: settings.Slack.Mentions},
			AutoReply: settings.AutoReply, Prompt: settings.Prompt, Agreement: settings.Agreement,
			BudgetTokens: settings.BudgetTokens, TailTokens: settings.TailTokens, SegmentTokens: settings.SegmentTokens,
			FoldTokens: settings.FoldTokens, FoldTargetTokens: settings.FoldTargetTokens, MergeFanIn: settings.FanIn(),
			Instructions:      localapi.ResidentInstructions(settings.Instructions),
			PrewarmDailyLimit: settings.PrewarmDailyLimit, PrewarmMinutes: settings.PrewarmMinutes,
			VoiceInstructions: settings.VoiceInstructions,
		},
		SlackEnabled: s.Engine.Config.SlackConfigured, Units: view.Units, Applies: view.Applies, Instructions: view.Instructions, Prewarm: view.Prewarm,
		VoiceCallInstructions: view.VoiceCallInstructions}
}

// residentSettings is GET .../resident/settings; with provider and model in
// the query it shows the defaults a new Resident on that model starts with.
func (s *server) residentSettings(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	var view engine.ResidentSettingsView
	var err error
	if query.Has("provider") || query.Has("model") {
		view, err = s.Engine.ResidentDefaults(r.Context(), query.Get("provider"), query.Get("model"))
	} else {
		view, err = s.Engine.ResidentSettings(r.Context())
	}
	if errors.Is(err, store.ErrInvalidState) {
		return invalid("%v", err)
	}
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, s.residentSettingsView(view))
}

func (s *server) updateResidentSettings(w http.ResponseWriter, r *http.Request) error {
	var request localapi.ResidentSettingsRequest
	if err := decodeStrict(r.Body, &request); err != nil {
		return err
	}
	if !request.Preview && request.Revision == "" {
		return invalid("a write needs the revision of the latest read")
	}
	settings, err := residentStoreSettings(request.Settings)
	if err != nil {
		return err
	}
	view, err := s.Engine.UpdateResidentSettings(r.Context(), request.Revision, settings, request.Preview)
	switch {
	case errors.Is(err, store.ErrNotFound):
		e := apiError(http.StatusNotFound, localapi.CodeNotFound, "no Resident in this profile")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNoResident}
		return e
	case errors.Is(err, engine.ErrStaleResidentSettings):
		return apiError(http.StatusConflict, localapi.CodeConflict, err.Error())
	case errors.Is(err, engine.ErrResidentOff):
		return apiError(http.StatusForbidden, localapi.CodeReadOnly, err.Error())
	case errors.Is(err, store.ErrInvalidState):
		return invalid("%v", err)
	case err != nil:
		return err
	}
	return writeJSON(w, http.StatusOK, s.residentSettingsView(view))
}
