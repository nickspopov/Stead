package engine

import (
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/rollbacktest"
)

// The strictly read records of this package as v0.2.37-alpha declares them; see
// package rollbacktest.
type (
	earlierGoalRuntime struct {
		GoalID       string `json:"goalID"`
		Suspended    string `json:"suspended,omitempty"`
		UsageUnknown bool   `json:"usageUnknown,omitempty"`
		InFlight     bool   `json:"inFlight,omitempty"`
		ResumeIntent *struct {
			ID         string `json:"id"`
			Generation int64  `json:"generation"`
		} `json:"resumeIntent,omitempty"`
	}
	earlierGoalRecord struct {
		GoalID   string `json:"goalID"`
		SetBy    string `json:"setBy"`
		Turns    int64  `json:"turns"`
		PausedAt int64  `json:"pausedAt,omitempty"`
		PausedNS int64  `json:"pausedNS,omitempty"`
		Closed   bool   `json:"closed,omitempty"`
	}
	earlierGoalWake struct {
		GoalID string `json:"goalID"`
		ID     string `json:"id"`
	}
	earlierReflectionSettings struct {
		Trigger   string `json:"trigger"`
		StepCount int    `json:"step_count"`
		Model     string `json:"model"`
		Thinking  string `json:"thinking"`
	}
	earlierReflectionCursor struct {
		ThroughID      int64  `json:"through_id"`
		CompactionNS   int64  `json:"compaction_ns"`
		Partial        bool   `json:"partial"`
		RetryAfterRuns int    `json:"retry_after_runs"`
		LastStatus     string `json:"last_status"`
		LastRevision   string `json:"last_revision"`
	}
	earlierReflectionRun struct {
		ID           string `json:"id"`
		Conversation string `json:"conversation"`
		Child        string `json:"child"`
		Base         string `json:"base"`
		ThroughID    int64  `json:"through_id"`
		Partial      bool   `json:"partial"`
		HighWater    int64  `json:"high_water"`
		SkippedTo    int64  `json:"skipped_to,omitempty"`
		CompactionNS int64  `json:"compaction_ns"`
		Status       string `json:"status"`
		Commits      int    `json:"commits,omitempty"`
	}
	earlierReflectionCleanup struct {
		Conversation string `json:"conversation"`
		Child        string `json:"child"`
		After        int64  `json:"after,omitempty"`
	}
	earlierFoldUsage struct {
		Calls        int64 `json:"calls"`
		Cancelled    int64 `json:"cancelled"`
		Errors       int64 `json:"errors"`
		UnknownUsage int64 `json:"unknownUsage"`
		DurationNS   int64 `json:"durationNS"`
		Tokens       struct {
			Input       int64 `json:"input"`
			Output      int64 `json:"output"`
			TotalTokens int64 `json:"totalTokens"`
			CacheRead   int64 `json:"cacheRead,omitempty"`
			CacheWrite  int64 `json:"cacheWrite,omitempty"`
		} `json:"tokens"`
	}
	earlierPrewarmUsage struct {
		Day          string     `json:"day"`
		Attempts     int64      `json:"attempts"`
		Hits         int64      `json:"hits"`
		Errors       int64      `json:"errors"`
		Cancelled    int64      `json:"cancelled"`
		UnknownUsage int64      `json:"unknown_usage"`
		Input        int64      `json:"input"`
		CacheRead    int64      `json:"cache_read"`
		CacheWrite   int64      `json:"cache_write"`
		Output       int64      `json:"output"`
		LastAt       *time.Time `json:"last_at"`
		LastOutcome  string     `json:"last_outcome"`
	}
	earlierResidentRoutingFile struct {
		Conversation string `json:"conversation"`
		Epoch        int64  `json:"epoch"`
		SavedAt      string `json:"savedAt"`
		Slack        struct {
			DM       bool `json:"dm"`
			Mentions bool `json:"mentions"`
		} `json:"slack"`
	}
	earlierSourceDefinition struct {
		Command []string `json:"command,omitempty"`
		Python  string   `json:"python,omitempty"`
		Refresh *int     `json:"refresh,omitempty"`
		Timeout *int     `json:"timeout,omitempty"`
	}
)

func TestEarlierReleaseReadsTheRecords(t *testing.T) {
	for name, record := range map[string]struct{ now, earlier any }{
		"goal runtime":        {&goalRuntime{}, &earlierGoalRuntime{}},
		"goal record":         {&goalRecord{}, &earlierGoalRecord{}},
		"goal wake":           {&goalWake{}, &earlierGoalWake{}},
		"reflection settings": {&ReflectionSettings{}, &earlierReflectionSettings{}},
		"reflection cursor":   {&reflectionCursor{}, &earlierReflectionCursor{}},
		"reflection run":      {&reflectionRun{}, &earlierReflectionRun{}},
		"reflection cleanup":  {&[]reflectionCleanup{}, &[]earlierReflectionCleanup{}},
		"fold usage":          {&foldUsage{}, &earlierFoldUsage{}},
		"prewarm usage":       {&PrewarmUsage{}, &earlierPrewarmUsage{}},
		"Slack routing file":  {&residentRoutingFile{}, &earlierResidentRoutingFile{}},
		"board source":        {&sourceDefinition{}, &earlierSourceDefinition{}},
	} {
		t.Run(name, func(t *testing.T) {
			rollbacktest.Fill(t, record.now)
			rollbacktest.Read(t, record.now, record.earlier)
		})
	}
}
