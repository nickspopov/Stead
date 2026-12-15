package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nickspopov/stead/internal/store"
)

// ResidentSettingsPatch names the Resident settings an owner or the Resident
// may change; an omitted field keeps its value. Agreement, mode and model are
// not part of it.
type ResidentSettingsPatch struct {
	Slack         *ResidentSlackPatch        `json:"slack,omitempty"`
	AutoReply     *bool                      `json:"autoReply,omitempty"`
	Prompt        *string                    `json:"prompt,omitempty"`
	BudgetTokens  *int                       `json:"budgetTokens,omitempty"`
	TailTokens    *int                       `json:"tailTokens,omitempty"`
	SegmentTokens *int                       `json:"segmentTokens,omitempty"`
	FoldTokens    *int                       `json:"foldTokens,omitempty"`
	MergeFanIn    *int                       `json:"mergeFanIn,omitempty"`
	Instructions  *ResidentInstructionsPatch `json:"instructions,omitempty"`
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
}

var residentSettingUnits = map[string]string{
	"budgetTokens":  "estimated tokens of the visible context; folding starts above the smaller of this and the model's input limit (context.inspect reports it as compactAt)",
	"tailTokens":    "estimated units of the newest history kept verbatim, one unit per UTF-8 byte of text",
	"segmentTokens": "estimated units per folded segment, one unit per UTF-8 byte of text",
	"foldTokens":    "UTF-8 bytes at most per fold text",
	"mergeFanIn":    "folds of one level merged into one fold of the next level",
	"prompt":        "UTF-8 bytes, at most 65536",
	"autoReply":     "true: a run's final text answers its input as usual; false: only explicit actions publish",
	"slack":         "dm and mentions: whether Slack direct messages and @mentions from the owner are routed here; neither grants sending",
}

const residentSettingsApply = "A change starts no run and wakes nothing. slack.dm and slack.mentions apply to the next inbound Slack event. Every other setting, autoReply included, applies from the next run: the run in progress keeps the snapshot it was admitted with, prompt, Instructions and autoReply for its own input included."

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
	set(&s.MergeFanIn, p.MergeFanIn)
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
		Prewarm: "unsupported", Units: residentSettingUnits, Applies: residentSettingsApply, Instructions: block}, nil
}

// ResidentSettings returns the owner's view of the Resident settings, also
// while it is stopping or Off.
func (e *Engine) ResidentSettings(ctx context.Context) (ResidentSettingsView, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	return e.residentSettingsView(ctx, id, state)
}

// UpdateResidentSettings applies patch for the owner; see updateResidentSettings.
func (e *Engine) UpdateResidentSettings(ctx context.Context, revision string, patch ResidentSettingsPatch, preview bool) (ResidentSettingsView, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentSettingsView{}, err
	}
	return e.updateResidentSettings(ctx, id, revision, patch, preview)
}

// updateResidentSettings applies patch to the settings of Resident id at
// revision. A preview validates and renders the result without writing; a
// write needs revision and an On Resident and wakes nothing.
func (e *Engine) updateResidentSettings(ctx context.Context, id, revision string, patch ResidentSettingsPatch, preview bool) (ResidentSettingsView, error) {
	if !preview && (revision == "" || patch.empty()) {
		return ResidentSettingsView{}, errors.New("resident settings: a write needs revision from the latest read and at least one setting")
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
			return ResidentSettingsView{}, fmt.Errorf("resident settings: revision %s is stale, the current one is %s; read the settings again: %w", revision, current, store.ErrInvalidState)
		}
	}
	next := patch.apply(state.Settings)
	if err = next.Validate(); err != nil {
		return ResidentSettingsView{}, err
	}
	if !preview {
		if state.Mode != store.ResidentOn {
			return ResidentSettingsView{}, fmt.Errorf("resident settings: the Resident is %s; settings change only while it is On: %w", state.Mode, store.ErrInvalidState)
		}
		if err = e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, next); err != nil {
			return ResidentSettingsView{}, err
		}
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
	return e.updateResidentSettings(ctx, caller, a.Revision, a.ResidentSettingsPatch, a.Preview)
}
