package engine

import (
	"os"
	"regexp"
	"testing"
)

// Every stead.<namespace>.<method> convenience in the Python client must name a
// registered capability; a stale entry fails only at model runtime otherwise.
func TestPythonClientNamespacesMatchCapabilityCatalog(t *testing.T) {
	source, err := os.ReadFile("../../python/stead_client/__init__.py")
	if err != nil {
		t.Fatal(err)
	}
	namespaces := regexp.MustCompile(`"([a-z]+)"\s*(?:,|:)\s*\(([^)]*)\)`).FindAllStringSubmatch(string(source), -1)
	methods := regexp.MustCompile(`"([a-z_]+)"`)
	checked := 0
	for _, namespace := range namespaces {
		for _, method := range methods.FindAllStringSubmatch(namespace[2], -1) {
			name := namespace[1] + "." + method[1]
			if _, ok := capabilityCatalog[name]; !ok {
				t.Errorf("python client lists unregistered capability %s", name)
			}
			checked++
		}
	}
	if checked < 50 {
		t.Fatalf("parsed only %d client methods; update the test pattern", checked)
	}
}

// The arguments the Python client takes positionally must exist in the
// contract of their capability.
func TestPythonClientPositionalArgumentsMatchContracts(t *testing.T) {
	source, err := os.ReadFile("../../python/stead_client/__init__.py")
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile(`"([a-z_]+)"`)
	entries := regexp.MustCompile(`"([a-z_]+\.[a-z_]+)": \(([^)]*)\)`).FindAllStringSubmatch(string(source), -1)
	for _, entry := range entries {
		capability, ok := capabilityCatalog[entry[1]]
		if !ok {
			t.Errorf("positional arguments of unregistered capability %s", entry[1])
			continue
		}
		for _, name := range quoted.FindAllStringSubmatch(entry[2], -1) {
			if _, ok := capability.Arguments[name[1]]; !ok {
				t.Errorf("%s has no argument %s", entry[1], name[1])
			}
		}
	}
	if len(entries) < 15 {
		t.Fatalf("parsed only %d entries; update the test pattern", len(entries))
	}
}
