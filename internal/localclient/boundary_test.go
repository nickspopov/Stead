package localclient

import (
	"os/exec"
	"strings"
	"testing"
)

// Clients talk to the daemon through the local API only, and the core binary
// links no terminal UI.
func TestClientsAndCoreStayApart(t *testing.T) {
	const module = "github.com/nickspopov/stead/"
	for target, forbidden := range map[string][]string{
		"internal/localapi":    {module + "internal/store", module + "internal/engine", module + "internal/tasks"},
		"internal/localclient": {module + "internal/store", module + "internal/engine", module + "internal/tasks"},
		"cmd/stead-tui":        {module + "internal/store", module + "internal/engine", module + "internal/tasks"},
		"cmd/stead":            {module + "internal/tui", "github.com/charmbracelet/bubbletea"},
	} {
		out, err := exec.Command("go", "list", "-deps", module+target).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", target, err)
		}
		deps := strings.Fields(string(out))
		for _, dep := range deps {
			for _, name := range forbidden {
				if dep == name {
					t.Errorf("%s links %s; see Principles in AGENTS.md", target, name)
				}
			}
		}
	}
}
