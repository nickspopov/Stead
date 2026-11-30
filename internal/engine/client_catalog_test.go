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
