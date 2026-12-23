package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/nickspopov/stead/internal/store"
)

// residentToolsRoomTokens is the part of the model window that a new
// Resident's default budget leaves for tool definitions.
const residentToolsRoomTokens = 32_000

// residentDefaults are the settings a new Resident on config's model starts
// with: the store defaults, with the budget lowered where the model window
// less the Resident prompt and residentToolsRoomTokens is smaller, and a
// verbatim tail of 40% of that budget. A window that leaves no valid budget
// is an error wrapping store.ErrInvalidState.
func (e *Engine) residentDefaults(ctx context.Context, config Config) (store.ResidentSettings, error) {
	settings := store.DefaultResidentSettings()
	model, err := e.catalogModel(ctx, config)
	if err != nil {
		return store.ResidentSettings{}, err
	}
	system, err := e.residentPrompt(ctx, residentPreviewSession, config, settings)
	if err != nil {
		return store.ResidentSettings{}, err
	}
	config.ContextWindow = e.ContextSizes.Window(config.Provider, config.Model)
	window := contextWindow(config, model)
	// Estimated tokens count about 3 UTF-8 bytes of text each, as in the units.
	room := window - len(system)/3 - residentToolsRoomTokens
	if room <= settings.SegmentTokens {
		return store.ResidentSettings{}, fmt.Errorf("resident settings: %s/%s has a window of %d tokens, which leaves %d for the context after the Resident prompt and %d for tools; a Resident needs more than one segment of %d: %w",
			config.Provider, config.Model, window, room, residentToolsRoomTokens, settings.SegmentTokens, store.ErrInvalidState)
	}
	settings.BudgetTokens = min(settings.BudgetTokens, room)
	settings.TailTokens = int(math.Round(float64(settings.BudgetTokens) * 0.4))
	return settings, nil
}

// ResidentDefaults is the view of the settings a new Resident on provider
// and model would start with; there must be no Resident yet.
func (e *Engine) ResidentDefaults(ctx context.Context, provider, model string) (ResidentSettingsView, error) {
	if _, err := e.Store.ResidentID(ctx); err == nil {
		return ResidentSettingsView{}, fmt.Errorf("resident settings: a Resident exists; defaults for a model are only for creating one: %w", store.ErrInvalidState)
	} else if !errors.Is(err, store.ErrNotFound) {
		return ResidentSettingsView{}, err
	}
	if provider == "" || model == "" || strings.Contains(model, "/") || e.ResolveModel == nil {
		return ResidentSettingsView{}, fmt.Errorf("resident settings: defaults need a provider and a bare model: %w", store.ErrInvalidState)
	}
	config := e.defaultConfig()
	var err error
	if config.Provider, config.Model, err = e.ResolveModel(ctx, provider+"/"+model); err != nil {
		return ResidentSettingsView{}, fmt.Errorf("resident settings: %w: %w", store.ErrInvalidState, err)
	}
	settings, err := e.residentDefaults(ctx, config)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	return e.absentResidentSettingsView(ctx, settings)
}

// ResidentSettingsPatch names the Resident settings the Resident may change
// with resident.settings; an omitted field keeps its value. Agreement, mode,
// model and the owner's prewarm daily limit are not part of it.
type ResidentSettingsPatch struct {
	Slack             *ResidentSlackPatch        `json:"slack,omitempty"`
	AutoReply         *bool                      `json:"autoReply,omitempty"`
	Prompt            *string                    `json:"prompt,omitempty"`
	BudgetTokens      *int                       `json:"budgetTokens,omitempty"`
	TailTokens        *int                       `json:"tailTokens,omitempty"`
	SegmentTokens     *int                       `json:"segmentTokens,omitempty"`
	FoldTokens        *int                       `json:"foldTokens,omitempty"`
	FoldTargetTokens  *int                       `json:"foldTargetTokens,omitempty"`
	MergeFanIn        *int                       `json:"mergeFanIn,omitempty"`
	Instructions      *ResidentInstructionsPatch `json:"instructions,omitempty"`
	PrewarmMinutes    *int                       `json:"prewarmMinutes,omitempty"`
	VoiceInstructions *string                    `json:"voiceInstructions,omitempty"`
}

type ResidentSlackPatch struct {
	DM       *bool `json:"dm,omitempty"`
	Mentions *bool `json:"mentions,omitempty"`
}

type ResidentInstructionsPatch struct {
	Communication  *bool `json:"communication,omitempty"`
	Folding        *bool `json:"folding,omitempty"`
	Recall         *bool `json:"recall,omitempty"`
	Memory         *bool `json:"memory,omitempty"`
	Heartbeat      *bool `json:"heartbeat,omitempty"`
	SelfManagement *bool `json:"selfManagement,omitempty"`
}

// ResidentSettingsView is the Resident's settings as the next run uses them.
type ResidentSettingsView struct {
	Mode  string `json:"mode"`
	Epoch int64  `json:"epoch"`
	// Revision identifies mode, epoch and settings; a write must name the
	// revision it was based on.
	Revision string                 `json:"revision"`
	Settings store.ResidentSettings `json:"settings"`
	Units    map[string]string      `json:"units"`
	Applies  string                 `json:"applies"`
	// Instructions is the exact Instructions block the next run would show
	// with these settings, empty when it shows none.
	Instructions string `json:"instructions"`
	// Prewarm reports generation-free cache maintenance, not prompt caching during turns.
	Prewarm string `json:"prewarm"`
	// VoiceCallInstructions is the exact instructions string the next voice
	// call of the Resident would send with these settings.
	VoiceCallInstructions string `json:"voiceCallInstructions"`
}

// Keep zero visible in the agent API, even though legacy settings omit
// the token target from their persisted encoding and revision digest.
func (v ResidentSettingsView) MarshalJSON() ([]byte, error) {
	type view ResidentSettingsView
	type settings struct {
		store.ResidentSettings
		Target int `json:"foldTargetTokens"`
	}
	return json.Marshal(struct {
		view
		Settings settings `json:"settings"`
	}{view(v), settings{v.Settings, v.Settings.FoldTargetTokens}})
}

var residentSettingUnits = map[string]string{
	"budgetTokens":      "estimated tokens of the visible context; folding starts above the smaller of this and the model's input limit (context.inspect reports it as compactAt)",
	"tailTokens":        "estimated tokens of the newest history kept verbatim in whole message groups: about one token per 3 UTF-8 bytes of text, plus message framing and media; provider request envelopes are not counted",
	"segmentTokens":     "estimated tokens of text per closed segment of whole message groups with at least 4 messages; media does not count",
	"foldTokens":        "UTF-8 bytes at most per fold text, used only while foldTargetTokens is 0",
	"foldTargetTokens":  "estimated tokens a fold aims at, below segmentTokens and at most 16000; 0 caps folds at foldTokens bytes instead. Change one of foldTokens and foldTargetTokens at a time; foldTokens changes only while foldTargetTokens is 0",
	"mergeFanIn":        "folds of one level merged into one fold of the next level",
	"prompt":            "UTF-8 bytes, at most 65536",
	"autoReply":         "true: a run's final text answers its input as usual; false: only explicit actions publish",
	"slack":             "dm and mentions: whether Slack direct messages and @mentions from the owner are routed here; neither grants sending",
	"prewarmDailyLimit": "cache maintenance requests per UTC day, 0 to 36; the owner's grant, 0 grants none",
	"prewarmMinutes":    "idle minutes before a cache maintenance request, 0 (paused) or 40 to 50; a positive value needs a positive prewarmDailyLimit",
	"voiceInstructions": "UTF-8 bytes, at most 8192; appended to the instructions of the Resident's voice calls (voiceCallInstructions shows the result)",
}

const residentSettingsApply = "A change starts no run and wakes nothing. slack.dm and slack.mentions apply to the next inbound Slack event. Every other setting, autoReply included, applies from the next run: the run in progress keeps the snapshot it was admitted with, prompt, Instructions and autoReply for its own input included. voiceInstructions applies from the next voice call; a call in progress keeps the instructions it started with."

func (p ResidentSettingsPatch) empty() bool {
	return p == ResidentSettingsPatch{}
}

func (p ResidentSettingsPatch) apply(s store.ResidentSettings) store.ResidentSettings {
	set := func(dst *int, src *int) {
		if src != nil {
			*dst = *src
		}
	}
	if p.Prompt != nil {
		s.Prompt = *p.Prompt
	}
	if p.VoiceInstructions != nil {
		s.VoiceInstructions = *p.VoiceInstructions
	}
	if p.AutoReply != nil {
		s.AutoReply = *p.AutoReply
	}
	if p.Slack != nil {
		if p.Slack.DM != nil {
			s.Slack.DM = *p.Slack.DM
		}
		if p.Slack.Mentions != nil {
			s.Slack.Mentions = *p.Slack.Mentions
		}
	}
	set(&s.BudgetTokens, p.BudgetTokens)
	set(&s.TailTokens, p.TailTokens)
	set(&s.SegmentTokens, p.SegmentTokens)
	set(&s.FoldTokens, p.FoldTokens)
	set(&s.FoldTargetTokens, p.FoldTargetTokens)
	set(&s.MergeFanIn, p.MergeFanIn)
	set(&s.PrewarmMinutes, p.PrewarmMinutes)
	if i := p.Instructions; i != nil {
		for _, flag := range []struct {
			dst *bool
			src *bool
		}{{&s.Instructions.Communication, i.Communication}, {&s.Instructions.Folding, i.Folding}, {&s.Instructions.Recall, i.Recall},
			{&s.Instructions.Memory, i.Memory}, {&s.Instructions.Heartbeat, i.Heartbeat}, {&s.Instructions.SelfManagement, i.SelfManagement}} {
			if flag.src != nil {
				*flag.dst = *flag.src
			}
		}
	}
	return s
}

func residentRevision(state store.ResidentState) (string, error) {
	encoded, err := json.Marshal(state.Settings)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%d\n%s", state.Mode, state.Epoch, encoded))
	return hex.EncodeToString(sum[:8]), nil
}

func (e *Engine) residentSettingsView(ctx context.Context, id string, state store.ResidentState) (ResidentSettingsView, error) {
	revision, err := residentRevision(state)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	scoped, err := e.scopedInstructions(ctx, id)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	block := residentInstructions(e.Config.MemoryPrompt, state.Settings, e.Config.SlackConfigured, scoped)
	settings := state.Settings
	settings.MergeFanIn = settings.FanIn()
	return ResidentSettingsView{Mode: state.Mode, Epoch: state.Epoch, Revision: revision, Settings: settings,
		Prewarm: e.prewarmCapability(ctx, id, state.Mode), Units: residentSettingUnits, Applies: residentSettingsApply, Instructions: block,
		VoiceCallInstructions: e.ResidentVoiceInstructions(settings.VoiceInstructions)}, nil
}

// ResidentAbsent is ResidentSettingsView.Mode in a profile without a Resident.
const ResidentAbsent = "absent"

// residentPreviewSession stands in for the conversation of a Resident not yet
// created: no conversation has this ID, so its snapshot holds only the
// agent-shared instructions, exactly what a new Resident starts with.
const residentPreviewSession = "resident-preview"

func (e *Engine) absentResidentSettingsView(ctx context.Context, settings store.ResidentSettings) (ResidentSettingsView, error) {
	view, err := e.residentSettingsView(ctx, residentPreviewSession, store.ResidentState{Mode: ResidentAbsent, Settings: settings})
	view.Revision = ""
	return view, err
}

// ResidentSettings returns the owner's view of the Resident settings, also
// while it is stopping or Off. Without a Resident it shows the unfitted defaults,
// with mode ResidentAbsent and no revision.
func (e *Engine) ResidentSettings(ctx context.Context) (ResidentSettingsView, error) {
	id, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		// The profile default may not be usable for a Resident. The form
		// requests a fit only after the owner chooses a model.
		return e.absentResidentSettingsView(ctx, store.DefaultResidentSettings())
	}
	if err != nil {
		return ResidentSettingsView{}, err
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	return e.residentSettingsView(ctx, id, state)
}

// UpdateResidentSettings replaces all Resident settings for the owner,
// agreement included. A preview also works without a Resident, at revision "";
// a write without one is store.ErrNotFound. See updateResidentSettings.
func (e *Engine) UpdateResidentSettings(ctx context.Context, revision string, settings store.ResidentSettings, preview bool) (ResidentSettingsView, error) {
	replace := func(store.ResidentSettings) store.ResidentSettings { return settings }
	id, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) && preview {
		if revision != "" {
			return ResidentSettingsView{}, fmt.Errorf("resident settings: revision %s is stale, there is no Resident: %w", revision, ErrStaleResidentSettings)
		}
		if err = settings.Validate(); err != nil {
			return ResidentSettingsView{}, err
		}
		return e.absentResidentSettingsView(ctx, settings)
	}
	if err != nil {
		return ResidentSettingsView{}, err
	}
	return e.updateResidentSettings(ctx, id, revision, replace, preview)
}

// ErrStaleResidentSettings reports a write or preview based on a revision that
// is no longer current; read the settings again.
var ErrStaleResidentSettings = errors.New("stale resident settings revision")

// updateResidentSettings applies change to the settings of Resident id at
// revision. A preview validates and renders the result without writing; a
// write needs revision and an On Resident (else ErrResidentOff) and wakes
// nothing.
func (e *Engine) updateResidentSettings(ctx context.Context, id, revision string, change func(store.ResidentSettings) store.ResidentSettings, preview bool) (ResidentSettingsView, error) {
	if !preview && revision == "" {
		return ResidentSettingsView{}, errors.New("resident settings: a write needs revision from the latest read")
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	if revision != "" {
		current, err := residentRevision(state)
		if err != nil {
			return ResidentSettingsView{}, err
		}
		if current != revision {
			return ResidentSettingsView{}, fmt.Errorf("resident settings: revision %s is stale, the current one is %s; read the settings again: %w", revision, current, ErrStaleResidentSettings)
		}
	}
	next := change(state.Settings)
	if err = state.Settings.ValidateFoldEdit(next); err != nil {
		return ResidentSettingsView{}, err
	}
	if err = next.Validate(); err != nil {
		return ResidentSettingsView{}, err
	}
	if !preview {
		if state.Mode != store.ResidentOn {
			return ResidentSettingsView{}, fmt.Errorf("resident settings: the Resident is %s; settings change only while it is On: %w", state.Mode, ErrResidentOff)
		}
		if err = e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, next); errors.Is(err, store.ErrInvalidState) {
			return ResidentSettingsView{}, fmt.Errorf("%w: %w", ErrStaleResidentSettings, err)
		} else if err != nil {
			return ResidentSettingsView{}, err
		}
		e.ObserveResidentChanged(ctx, id)
	}
	state.Settings = next
	return e.residentSettingsView(ctx, id, state)
}

// residentSettingsCall is resident.settings: only the Resident itself, while On,
// reads or changes its own settings.
func (e *Engine) residentSettingsCall(ctx context.Context, caller string, args json.RawMessage) (any, error) {
	var a struct {
		ResidentSettingsPatch
		Revision string `json:"revision"`
		Preview  bool   `json:"preview"`
	}
	if err := strictHarnessJSON(args, &a); err != nil {
		return nil, argumentError{err}
	}
	state, err := e.Store.Resident(ctx, caller)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errors.New("resident.settings: only the Resident conversation has settings")
	}
	if err != nil {
		return nil, err
	}
	if state.Mode != store.ResidentOn {
		return nil, ErrResidentOff
	}
	if a.ResidentSettingsPatch.empty() && a.Revision == "" && !a.Preview {
		return e.residentSettingsView(ctx, caller, state)
	}
	if !a.Preview && a.ResidentSettingsPatch.empty() {
		return nil, errors.New("resident settings: a write needs revision from the latest read and at least one setting")
	}
	return e.updateResidentSettings(ctx, caller, a.Revision, a.ResidentSettingsPatch.apply, a.Preview)
}
