package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ModelUsage is the prompt size a provider reported for a conversation's
// latest model call. PromptTokens is input plus cache read and cache write.
type ModelUsage struct {
	Model        string
	PromptTokens int
	StartedNS    int64
}

// LatestModelUsage reads the newest model event of a conversation that reported
// usage; the zero value means there is none. Detail has the engine's shape
// "provider/model[→served] in=N out=N [cache_read=N cache_write=N]".
func (s *Store) LatestModelUsage(ctx context.Context, conversationID string) (ModelUsage, error) {
	var started int64
	var detail string
	err := s.db.QueryRowContext(ctx, `SELECT started_ns,detail FROM run_events WHERE conversation_id=? AND kind='model' AND detail LIKE '% in=%' ORDER BY id DESC LIMIT 1`, conversationID).Scan(&started, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return ModelUsage{}, nil
	}
	if err != nil {
		return ModelUsage{}, fmt.Errorf("read model usage: %w", err)
	}
	fields := strings.Fields(detail)
	// A fallback answer still anchors the requested model: the next request asks for it again.
	model, _, _ := strings.Cut(fields[0], "→")
	usage := ModelUsage{Model: model, StartedNS: started}
	for _, field := range fields[1:] {
		key, raw, _ := strings.Cut(field, "=")
		n, err := strconv.Atoi(raw)
		if err != nil {
			return ModelUsage{}, nil
		}
		switch key {
		case "in", "cache_read", "cache_write":
			usage.PromptTokens += n
		}
	}
	return usage, nil
}
