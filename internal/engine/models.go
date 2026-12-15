package engine

import (
	"encoding/json"
	"errors"
	"github.com/nickspopov/stead/internal/provider"
	"strings"
)

func (e *Engine) findModels(raw json.RawMessage) (json.RawMessage, error) {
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
	result := []provider.Model{}
	query := strings.ToLower(a.Query)
	for _, model := range e.Catalog() {
		if strings.Contains(strings.ToLower(model.Provider+"/"+model.ID+" "+model.Name), query) {
			result = append(result, model)
			if len(result) == a.Limit {
				break
			}
		}
	}
	return json.Marshal(result)
}
func init() {
	registerCapabilities(Capability{"models.search", "Search the supported catalog loaded at runtime startup, plus agy models once an agy model was used; metadata is not proof of credentials or account access.", map[string]string{"query": "substring in provider, model ID or name", "limit": "integer 1..20, default8"}})
}
