package store

import (
	"encoding/json"
	"testing"

	"github.com/nickspopov/stead/internal/rollbacktest"
)

// The settings column as v0.2.37-alpha declares it; see package rollbacktest.
type earlierResidentSettings struct {
	Slack struct {
		DM       bool `json:"dm"`
		Mentions bool `json:"mentions"`
	} `json:"slack"`
	AutoReply        bool   `json:"autoReply"`
	Prompt           string `json:"prompt"`
	Agreement        bool   `json:"agreement"`
	BudgetTokens     int    `json:"budgetTokens"`
	TailTokens       int    `json:"tailTokens"`
	SegmentTokens    int    `json:"segmentTokens"`
	FoldTokens       int    `json:"foldTokens"`
	FoldTargetTokens int    `json:"foldTargetTokens,omitempty"`
	MergeFanIn       int    `json:"mergeFanIn,omitempty"`
	Instructions     struct {
		Communication  bool `json:"communication"`
		Folding        bool `json:"folding"`
		Recall         bool `json:"recall"`
		Memory         bool `json:"memory"`
		Heartbeat      bool `json:"heartbeat"`
		SelfManagement bool `json:"selfManagement"`
	} `json:"instructions"`
	PrewarmDailyLimit int    `json:"prewarmDailyLimit"`
	PrewarmMinutes    int    `json:"prewarmMinutes"`
	VoiceInstructions string `json:"voiceInstructions"`
}

func TestEarlierReleaseReadsTheResidentSettings(t *testing.T) {
	var settings ResidentSettings
	rollbacktest.Fill(t, &settings)
	column, _, err := encodeResidentSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	rollbacktest.Read(t, json.RawMessage(column), &earlierResidentSettings{})
}
