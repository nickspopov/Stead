package provider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The Node bridge declares python_repl itself; both must describe it alike.
func TestNodeBridgeToolDescriptionMatches(t *testing.T) {
	core, err := os.ReadFile("../../provider/core.mjs")
	if err != nil {
		t.Fatal(err)
	}
	var quoted strings.Builder
	encoder := json.NewEncoder(&quoted)
	encoder.SetEscapeHTML(false)
	if err = encoder.Encode(ToolDescription); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(core), "description: "+strings.TrimSpace(quoted.String())+",") {
		t.Fatal("provider/core.mjs python_repl description differs from provider.ToolDescription")
	}
}
