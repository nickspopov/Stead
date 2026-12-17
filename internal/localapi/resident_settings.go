package localapi

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ResidentSettings is the full set of Resident settings on the wire. A
// request carries every field explicitly: decoding refuses an omitted,
// null or unknown field at any level.
type ResidentSettings struct {
	Slack         ResidentSlack `json:"slack"`
	AutoReply     bool          `json:"autoReply"`
	Prompt        string        `json:"prompt"`
	Agreement     bool          `json:"agreement"`
	BudgetTokens  int           `json:"budgetTokens"`
	TailTokens    int           `json:"tailTokens"`
	SegmentTokens int           `json:"segmentTokens"`
	FoldTokens    int           `json:"foldTokens"`
	// FoldTargetTokens is the estimated tokens a fold aims at; 0 caps folds
	// at FoldTokens UTF-8 bytes instead. A change edits one of the two, and
	// FoldTokens only while FoldTargetTokens is 0.
	FoldTargetTokens int                  `json:"foldTargetTokens"`
	MergeFanIn       int                  `json:"mergeFanIn"`
	Instructions     ResidentInstructions `json:"instructions"`
	// PrewarmDailyLimit is the owner's grant of cache maintenance requests
	// per UTC day, 0 to 36. PrewarmMinutes is 0 (off) or 40 to 50 idle
	// minutes; a positive value needs a positive PrewarmDailyLimit.
	PrewarmDailyLimit int `json:"prewarmDailyLimit"`
	PrewarmMinutes    int `json:"prewarmMinutes"`
	// VoiceInstructions, at most 8192 UTF-8 bytes, is appended to the
	// instructions of the Resident's voice calls from the next call.
	VoiceInstructions string `json:"voiceInstructions"`
}

// ResidentSlack routes the owner's Slack direct messages and @mentions to the
// Resident; neither grants sending.
type ResidentSlack struct {
	DM       bool `json:"dm"`
	Mentions bool `json:"mentions"`
}

// ResidentInstructions selects the generated working notes the Resident sees.
type ResidentInstructions struct {
	Communication  bool `json:"communication"`
	Folding        bool `json:"folding"`
	Recall         bool `json:"recall"`
	Memory         bool `json:"memory"`
	Heartbeat      bool `json:"heartbeat"`
	SelfManagement bool `json:"selfManagement"`
}

// ResidentSettingsView is GET and POST /v1/profiles/{profile}/resident/settings.
// Mode is on, stopping, off or absent; without a Resident, Settings are the
// defaults a new one starts with, Epoch is 0 and Revision is empty.
// Instructions is the exact Instructions block the next run would show, empty
// when it shows none; VoiceCallInstructions the exact instructions the next
// voice call of the Resident would send.
type ResidentSettingsView struct {
	SlackEnabled          bool              `json:"slackEnabled"`
	Mode                  string            `json:"mode"`
	Epoch                 int64             `json:"epoch"`
	Revision              string            `json:"revision"`
	Settings              ResidentSettings  `json:"settings"`
	Units                 map[string]string `json:"units"`
	Applies               string            `json:"applies"`
	Instructions          string            `json:"instructions"`
	Prewarm               string            `json:"prewarm"`
	VoiceCallInstructions string            `json:"voiceCallInstructions"`
}

// ResidentSettingsRequest is POST /v1/profiles/{profile}/resident/settings:
// replace all settings at Revision, or with Preview only render them. Every
// field is required.
type ResidentSettingsRequest struct {
	Revision string           `json:"revision"`
	Settings ResidentSettings `json:"settings"`
	Preview  bool             `json:"preview"`
}

// ResidentModeAbsent is ResidentSettingsView.Mode without a Resident.
const ResidentModeAbsent = "absent"

func (s *ResidentSettings) UnmarshalJSON(data []byte) error {
	type plain ResidentSettings
	return decodeExact(data, (*plain)(s))
}

func (r *ResidentSettingsRequest) UnmarshalJSON(data []byte) error {
	type plain ResidentSettingsRequest
	return decodeExact(data, (*plain)(r))
}

// decodeExact decodes data into out only when data has exactly the keys out
// encodes to, recursively for nested objects, with no null value.
func decodeExact(data []byte, out any) error {
	shape, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err = sameKeys(data, shape, "value"); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

func sameKeys(data, shape json.RawMessage, path string) error {
	var want map[string]json.RawMessage
	if json.Unmarshal(shape, &want) != nil {
		return nil
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil || got == nil {
		return fmt.Errorf("%s must be an object", path)
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			return fmt.Errorf("unknown field %s in %s", key, path)
		}
	}
	for key, nested := range want {
		value, ok := got[key]
		if !ok || string(bytes.TrimSpace(value)) == "null" {
			return fmt.Errorf("field %s in %s is required and must not be null", key, path)
		}
		if err := sameKeys(value, nested, key); err != nil {
			return err
		}
	}
	return nil
}
