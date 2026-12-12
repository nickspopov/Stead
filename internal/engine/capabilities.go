package engine

import (
	"encoding/json"
	"slices"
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
	words := strings.Fields(strings.ToLower(query))
	items := []Capability{}
	for _, item := range capabilityCatalog {
		text := strings.ToLower(item.Name + " " + item.Description)
		missing := slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(text, word) })
		// With a namespace first, also allow a list of alternative actions.
		ns, action, _ := strings.Cut(item.Name, ".")
		alternative := len(words) > 2 && words[0] == ns && slices.ContainsFunc(words[1:], func(word string) bool {
			return strings.Contains(action, word)
		})
		if !missing || alternative {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

// CapabilityNamespaces lists the registered namespaces (the part of a method name
// before its first dot) that the Python client offers as stead.<namespace>,
// sorted. capabilities, images and shell are reached through stead.discover and
// stead.describe, attach_image and bash instead.
func CapabilityNamespaces() []string {
	seen := map[string]bool{"capabilities": true, "images": true, "shell": true}
	names := []string{}
	for name := range capabilityCatalog {
		namespace, _, _ := strings.Cut(name, ".")
		if !seen[namespace] {
			seen[namespace] = true
			names = append(names, namespace)
		}
	}
	sort.Strings(names)
	return names
}
func decodeArguments(raw json.RawMessage, out any) error { return json.Unmarshal(raw, out) }
