package engine

import (
	"encoding/json"
	"sort"
	"strings"
)

type Capability struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Arguments   map[string]string `json:"arguments"`
}

var capabilityCatalog = map[string]Capability{}

func registerCapabilities(items ...Capability) {
	for _, item := range items {
		capabilityCatalog[item.Name] = item
	}
}
func capabilitiesMatching(query string) []Capability {
	query = strings.ToLower(query)
	items := []Capability{}
	for _, item := range capabilityCatalog {
		if query == "" || strings.Contains(strings.ToLower(item.Name+" "+item.Description), query) {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}
func decodeArguments(raw json.RawMessage, out any) error { return json.Unmarshal(raw, out) }
