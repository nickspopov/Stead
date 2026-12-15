package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/kernel"
	mcpclient "github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/provider"
)

func oversizedMCPFixture(t *testing.T) (*mcpclient.Manager, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	s := sdk.NewServer(&sdk.Implementation{Name: "large-fixture", Version: "1"}, &sdk.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	s.AddTool(&sdk.Tool{Name: "large", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		calls.Add(1)
		return &sdk.CallToolResult{StructuredContent: map[string]any{"payload": strings.Repeat("界", kernel.MaxHostBytes)}}, nil
	})
	s.AddTool(&sdk.Tool{Name: "large_schema", InputSchema: map[string]any{"type": "object", "description": strings.Repeat("x", kernel.MaxHostBytes)}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, nil
	})
	ts := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil))
	t.Cleanup(ts.Close)
	home := t.TempDir()
	raw, _ := json.Marshal(mcpclient.Config{MCPServers: map[string]mcpclient.ServerConfig{"fixture": {Transport: "http", URL: ts.URL}}})
	if e := os.WriteFile(filepath.Join(home, "mcp.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	m := mcpclient.New(home)
	t.Cleanup(func() { _ = m.Close() })
	return m, calls
}
func TestMCPHostResultLimitsFailExplicitlyWithoutPartialSchemas(t *testing.T) {
	m, calls := oversizedMCPFixture(t)
	e := &Engine{MCP: m}
	_, err := e.mcpCapability(context.Background(), "mcp.call_tool", json.RawMessage(`{"connection_id":"fixture","tool":"large"}`))
	if err == nil || !strings.Contains(err.Error(), "tool already ran") || !strings.Contains(err.Error(), "could not be saved") || !strings.Contains(err.Error(), "do not repeat") {
		t.Fatalf("missing executed/unsaved warning %v", err)
	}
	if calls.Load() != 1 {
		t.Fatal("uncertain tool repeated")
	}
	raw, err := e.mcpCapability(context.Background(), "mcp.list_tools", json.RawMessage(`{"connection_id":"fixture"}`))
	if err == nil || raw != nil || !strings.Contains(err.Error(), "no partial schemas") {
		t.Fatalf("partial or generic discovery result %s %v", raw, err)
	}
}
func TestMCPActualKernelOversizedResultIsSavedAndReadBack(t *testing.T) {
	m, calls := oversizedMCPFixture(t)
	step := 0
	code := fmt.Sprintf(`import json, os
r = await stead.a.mcp.call_tool(connection_id="fixture", tool="large")
f = r["result_file"]
full = json.load(open(f["path"], encoding="utf-8"))
print(sorted(r), f["bytes"] == os.path.getsize(f["path"]), oct(os.stat(f["path"]).st_mode & 0o777), full == {"payload": "界" * %d})`, kernel.MaxHostBytes)
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		step++
		if step == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("large-mcp", code)}}, nil
		}
		last := r.Messages[len(r.Messages)-1].Text
		if !strings.Contains(last, "['note', 'result_file'] True 0o600 True") {
			t.Fatalf("oversized result not saved whole: %s", last)
		}
		return provider.Result{Text: "read back"}, nil
	})
	e, id := reviewEngine(t, p)
	e.MCP = m
	e.Config.BoardHome = t.TempDir()
	if _, err := e.Respond(context.Background(), id, "run once"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("tool call repeated")
	}
}
