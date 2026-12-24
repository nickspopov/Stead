package sessions

import (
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/rollbacktest"
)

// The catalog as v0.2.37-alpha declares it; see package rollbacktest.
type (
	earlierCatalog struct {
		Schema   int              `json:"schema"`
		Sessions []earlierSession `json:"sessions"`
	}
	earlierSession struct {
		CreatorID  string    `json:"creator_id,omitempty"`
		ID         string    `json:"id"`
		Name       string    `json:"name,omitempty"`
		Provider   string    `json:"provider,omitempty"`
		Model      string    `json:"model,omitempty"`
		Thinking   string    `json:"thinking,omitempty"`
		CWD        string    `json:"cwd,omitempty"`
		Background bool      `json:"background,omitempty"`
		Status     string    `json:"status"`
		CreatedAt  time.Time `json:"created_at"`
		UpdatedAt  time.Time `json:"updated_at"`
	}
)

func TestEarlierReleaseReadsTheCatalog(t *testing.T) {
	var c catalog
	rollbacktest.Fill(t, &c)
	rollbacktest.Read(t, c, &earlierCatalog{})
}
