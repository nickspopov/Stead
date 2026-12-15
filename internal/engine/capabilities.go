package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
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

// argumentError marks a failure to decode a capability call's own arguments,
// so the boundary can name the method contract without inspecting messages.
type argumentError struct{ err error }

func (e argumentError) Error() string { return e.err.Error() }
func (e argumentError) Unwrap() error { return e.err }

// withContract turns an argument error into an actionable one. The reason names
// argument keys and expected types but never quotes values; decoder messages are
// not forwarded because custom unmarshalers may embed the input. Other errors
// pass through unchanged.
func withContract(method string, args json.RawMessage, err error) error {
	var invalid argumentError
	if !errors.As(err, &invalid) {
		return err
	}
	item, ok := capabilityCatalog[method]
	if !ok {
		return err
	}
	reason := "an argument has an invalid value"
	var typed *json.UnmarshalTypeError
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		reason = "arguments must be one JSON object of keyword arguments"
	} else if unknown := slices.DeleteFunc(slices.Sorted(maps.Keys(fields)), func(key string) bool {
		_, ok := item.Arguments[key]
		return ok
	}); len(unknown) > 0 {
		reason = "unknown argument " + strings.Join(unknown, ", ")
	} else if errors.As(invalid.err, &typed) && typed.Field != "" {
		field, _, nested := strings.Cut(typed.Field, ".")
		reason = "argument " + field + " must be " + jsonKind(typed.Type)
		if raw := fields[field]; nested || len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
			reason = "invalid value in argument " + field
		} else if actual := strings.Fields(typed.Value); len(actual) > 0 && actual[0] != "number" {
			reason += ", not " + actual[0]
		}
	}
	contract := "none"
	if len(item.Arguments) > 0 {
		names := slices.Sorted(maps.Keys(item.Arguments))
		contract = strings.Join(names, "; ")
	}
	return fmt.Errorf("%s: invalid arguments: %s. Accepted keyword arguments: %s. See stead.describe(%q)", method, reason, contract, method)
}

func jsonKind(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Map, reflect.Struct:
		return "an object"
	case reflect.Interface:
		return "a JSON value"
	case reflect.Float32, reflect.Float64:
		return "a number in range"
	}
	return "an integer in range"
}
