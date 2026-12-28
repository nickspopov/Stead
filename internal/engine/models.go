package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nickspopov/stead/internal/provider"
	"strings"
)

// loadAgyModels adds agy's models to the catalog. It returns "" on success or
// when agy is not installed, else a failure label that is safe to show.
func (e *Engine) loadAgyModels(ctx context.Context) (string, error) {
	if e.PrepareModel == nil {
		return "", nil
	}
	err := e.PrepareModel(ctx, provider.AgyProvider, "")
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	class := provider.FailureClass(err)
	switch {
	case err == nil || class == "agy_missing":
		return "", nil
	case errors.Is(err, context.DeadlineExceeded):
		return "agy_timeout", nil
	case class == "":
		return "agy_unavailable", nil
	}
	return class, nil
}

func (e *Engine) listModels(ctx context.Context) (json.RawMessage, error) {
	if _, err := e.loadAgyModels(ctx); err != nil {
		return nil, err
	}
	return json.Marshal(e.Catalog())
}

// findModels loads agy's models only for a query that nothing loaded matches,
// so other searches never wait for the CLI.
func (e *Engine) findModels(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	if a.Limit == 0 {
		a.Limit = 8
	}
	if a.Limit < 1 || a.Limit > 20 {
		return nil, errors.New("model limit must be 1..20")
	}
	result := e.matchModels(a.Query, a.Limit)
	if len(result) == 0 {
		failure, err := e.loadAgyModels(ctx)
		if err != nil {
			return nil, err
		}
		if failure != "" {
			return nil, fmt.Errorf("models.search: no loaded model matches, and the installed agy CLI did not list its models (%s); if it is signed out, the owner must run agy and sign in", failure)
		}
		result = e.matchModels(a.Query, a.Limit)
	}
	return json.Marshal(result)
}

func (e *Engine) matchModels(query string, limit int) []provider.Model {
	result := []provider.Model{}
	query = strings.ToLower(query)
	for _, model := range e.Catalog() {
		if strings.Contains(strings.ToLower(model.Provider+"/"+model.ID+" "+model.Name), query) {
			result = append(result, model)
			if len(result) == limit {
				break
			}
		}
	}
	return result
}
func init() {
	registerCapabilities(Capability{"models.search", "Search the supported catalog. A query that no loaded model matches also asks an installed agy CLI for its models, which can take up to a minute the first time; until then other queries leave agy models out, so query agy to find them. An error names why agy could not list them. provider/id of a match is a model selector for agents.spawn, thinkingLevels its levels; metadata is not proof of credentials or account access.", map[string]string{"query": "substring in provider, model ID or name", "limit": "integer 1..20, default8"}})
}
