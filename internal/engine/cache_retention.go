package engine

import (
	"context"
	"encoding/json"
	"errors"
)

const cacheRetentionKey = "cache-retention/"

// ValidCacheRetention reports a pi-ai cacheRetention value.
func ValidCacheRetention(value string) bool {
	return value == "none" || value == "short" || value == "long"
}

// cacheRetentionOverride is the conversation's own setting; it wins over the
// spawn-time value (role or parent) and the home default.
func (e *Engine) cacheRetentionOverride(ctx context.Context, id string) (string, error) {
	raw, err := e.Store.GetState(ctx, cacheRetentionKey+id)
	if err != nil || raw == nil {
		return "", err
	}
	var value string
	err = json.Unmarshal(raw, &value)
	return value, err
}

type cacheRetentionState struct {
	Effective    string `json:"effective"`
	Conversation string `json:"conversation,omitempty"`
}

// cacheRetentionCall shows the effective retention; with retention it sets the
// conversation override, and an empty retention clears it.
func (e *Engine) cacheRetentionCall(ctx context.Context, id string, raw json.RawMessage) (any, error) {
	var a struct {
		Retention *string `json:"retention"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	if a.Retention != nil {
		if *a.Retention != "" && !ValidCacheRetention(*a.Retention) {
			return nil, errors.New("cache.retention: retention must be none, short, long or empty to clear")
		}
		value, _ := json.Marshal(*a.Retention)
		if err := e.Store.PutState(ctx, cacheRetentionKey+id, value); err != nil {
			return nil, err
		}
	}
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	override, err := e.cacheRetentionOverride(ctx, id)
	return cacheRetentionState{Effective: config.CacheRetention, Conversation: override}, err
}
