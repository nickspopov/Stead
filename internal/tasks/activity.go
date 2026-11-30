package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Activity derives from execution rows; it is not another persisted registry.
func (s *Service) Activity(ctx context.Context, id string) (activity string, elapsed float64, err error) {
	var status, kind string
	var started, finished int64
	err = s.db.QueryRowContext(ctx, `SELECT status,kind,started_ns,finished_ns FROM work WHERE conversation_id=? ORDER BY CASE WHEN status IN ('running','awaiting_response') THEN 0 ELSE 1 END,created_ns DESC LIMIT 1`, id).Scan(&status, &kind, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return "idle", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	activity = status
	if status == "running" {
		if kind == "engine" || kind == "a2a" {
			activity = "model run"
		} else {
			activity = kind
		}
	}
	if status == "awaiting_response" {
		activity = "steered into active run"
	}
	if started > 0 {
		end := finished
		if end == 0 && (status == "running" || status == "awaiting_response") {
			end = time.Now().UnixNano()
		}
		if end > started {
			elapsed = float64(end-started) / float64(time.Second)
		}
	}
	return activity, elapsed, nil
}
