package mcp

import (
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDeclaredToolErrorDetailIsRedactedAndBounded(t *testing.T) {
	cred := Credential{Headers: map[string]string{"Authorization": "Bearer private-token"}, Env: map[string]string{"KEY": "private-env"}}
	res := &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "invalid text field; private-token private-env " + strings.Repeat("界", 10000)}}}
	e := toolFailure(res, cred)
	kind(t, e, "McpToolError")
	if strings.Contains(e.Error(), "private-token") || strings.Contains(e.Error(), "private-env") || !strings.Contains(e.Error(), "invalid text field") || !strings.Contains(e.Error(), "[REDACTED]") || len(e.Error()) > 4400 || !utf8.ValidString(e.Error()) {
		t.Fatalf("unsafe or unhelpful tool error: %s", e)
	}
	if !strings.Contains(e.Error(), "outcome unknown") || !strings.Contains(e.Error(), "do not retry") {
		t.Fatal("uncertain write warning lost")
	}
}
