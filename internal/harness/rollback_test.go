package harness

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/rollbacktest"
)

// The stored document as v0.2.36-alpha declares it. Owners roll back, so this
// is what must still read a document written now; package rollbacktest says how
// a new field gets in.
type (
	earlierDocument struct {
		Schema      int             `json:"schema"`
		Entries     []earlierEntry  `json:"entries"`
		Refinements json.RawMessage `json:"refinements,omitempty"`
		Goal        *earlierGoal    `json:"goal,omitempty"`
	}
	earlierEntry struct {
		ID             string    `json:"id"`
		Kind           string    `json:"kind"`
		Title          string    `json:"title"`
		Content        string    `json:"content,omitempty"`
		Path           string    `json:"path,omitempty"`
		SkillReference string    `json:"skillReference,omitempty"`
		Model          string    `json:"model,omitempty"`
		Thinking       string    `json:"thinking,omitempty"`
		CWD            string    `json:"cwd,omitempty"`
		Memory         string    `json:"memory,omitempty"`
		CacheRetention string    `json:"cacheRetention,omitempty"`
		Version        int       `json:"version"`
		CreatedAt      time.Time `json:"createdAt"`
		UpdatedAt      time.Time `json:"updatedAt"`
	}
	earlierGoal struct {
		ID          string     `json:"id"`
		Objective   string     `json:"objective"`
		TokenBudget int64      `json:"tokenBudget"`
		TokensUsed  int64      `json:"tokensUsed"`
		Turns       int64      `json:"turns"`
		Status      string     `json:"status"`
		CreatedAt   time.Time  `json:"createdAt"`
		CompletedAt *time.Time `json:"completedAt,omitempty"`
		CancelledAt *time.Time `json:"cancelledAt,omitempty"`
	}
)

func TestEarlierReleaseReadsTheDocument(t *testing.T) {
	var d document
	rollbacktest.Fill(t, &d)
	rollbacktest.Read(t, d, &earlierDocument{})
}
