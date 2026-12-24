package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func fixtureServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, &sdk.ServerOptions{PageSize: 1, SupportedProtocolVersions: []string{"2025-11-25"}})
	for _, name := range []string{"echo", "second", "blocked", "slow", "fail"} {
		s.AddTool(&sdk.Tool{Name: name, Description: "fixture " + name + " " + os.Getenv("MCP_EXPLICIT_SECRET"), InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}, func(ctx context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if r.Params.Name == "slow" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if r.Params.Name == "fail" {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "text argument must not be empty"}}}, nil
			}
			if os.Getenv("MCP_FIXTURE_MODE") == "1" && (os.Getenv("MCP_AMBIENT_SECRET") != "" || os.Getenv("MCP_EXPLICIT_SECRET") != "explicit-private-token") {
				return nil, errors.New("environment isolation failed")
			}
			var args map[string]any
			_ = json.Unmarshal(r.Params.Arguments, &args)
			return &sdk.CallToolResult{StructuredContent: map[string]any{"name": r.Params.Name, "text": args["text"]}}, nil
		})
	}
	return s
}
func TestStdioFixtureProcess(t *testing.T) {
	if os.Getenv("MCP_FIXTURE_MODE") != "1" {
		return
	}
	s := fixtureServer()
	addWait(s)
	if e := s.Run(context.Background(), &sdk.StdioTransport{}); e != nil {
		os.Exit(2)
	}
	os.Exit(0)
}
func writeConfig(t *testing.T, home string, servers map[string]ServerConfig) {
	t.Helper()
	b, e := json.Marshal(Config{MCPServers: servers})
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(home, "mcp.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
}
func httpFixture(t *testing.T, s *sdk.Server) *httptest.Server {
	t.Helper()
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}
func newManager(t *testing.T) (*Manager, string) {
	t.Helper()
	home := t.TempDir()
	m := New(home)
	t.Cleanup(func() { _ = m.Close() })
	return m, home
}
func kind(t *testing.T, e error, want string) {
	t.Helper()
	var err *Error
	if !errors.As(e, &err) || err.Kind != want {
		t.Fatalf("error %v, want %s", e, want)
	}
}

func TestStdioProtocolPolicyIsolationAndReload(t *testing.T) {
	t.Setenv("MCP_AMBIENT_SECRET", "must-not-be-inherited")
	m, home := newManager(t)
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cfg := ServerConfig{Transport: "stdio", Command: exe, Args: []string{"-test.run=^TestStdioFixtureProcess$"}, Env: map[string]string{"MCP_FIXTURE_MODE": "1"}, CredentialRef: "fixture", DisabledTools: []string{"blocked"}}
	writeConfig(t, home, map[string]ServerConfig{"fixture": cfg})
	if e = m.SaveCredential("fixture", Credential{Env: map[string]string{"MCP_EXPLICIT_SECRET": "explicit-private-token"}}); e != nil {
		t.Fatal(e)
	}
	ps, e := m.ListPlugins(context.Background(), "", 50, "")
	if e != nil || ps.Plugins[0].ConnectionStatus != "pending" {
		t.Fatalf("unverified: %+v %v", ps, e)
	}
	tools, e := m.ListTools(context.Background(), "fixture")
	if e != nil {
		t.Fatal(e)
	}
	if len(tools) != 5 {
		t.Fatalf("pagination or policy lost tools: %+v", tools)
	}
	for _, tool := range tools {
		if strings.Contains(tool.Description, "explicit-private-token") {
			t.Fatal("credential in metadata")
		}
	}
	tools[0].InputSchema.(map[string]any)["mutated"] = true
	fresh, e := m.ListTools(context.Background(), "fixture")
	if e != nil {
		t.Fatal(e)
	}
	if fresh[0].InputSchema.(map[string]any)["mutated"] != nil {
		t.Fatal("schema alias")
	}
	got, e := m.CallTool(context.Background(), "fixture", "echo", map[string]any{"text": "hello"})
	if e != nil {
		t.Fatal(e)
	}
	if got.(map[string]any)["text"] != "hello" {
		t.Fatalf("result %+v", got)
	}
	_, e = m.CallTool(context.Background(), "fixture", "blocked", nil)
	kind(t, e, "PermissionError")
	_, e = m.CallTool(context.Background(), "fixture", "missing", nil)
	kind(t, e, "KeyError")
	_, e = m.CallTool(context.Background(), "fixture", "fail", nil)
	kind(t, e, "McpToolError")
	if !strings.Contains(e.Error(), "text argument must not be empty") {
		t.Fatal("declared tool error detail was lost")
	}
	cfg.EnabledTools = []string{"second"}
	writeConfig(t, home, map[string]ServerConfig{"fixture": cfg})
	ps, e = m.ListPlugins(context.Background(), "", 50, "")
	if e != nil || ps.Plugins[0].ConnectionStatus != "connected" || ps.Plugins[0].ToolCount != 1 {
		t.Fatalf("a choice of tools changed the connection: %+v %v", ps, e)
	}
	tools, e = m.ListTools(context.Background(), "fixture")
	if e != nil || len(tools) != 1 || tools[0].Name != "second" {
		t.Fatalf("reload %+v %v", tools, e)
	}
	cfg.EnabledTools = []string{}
	writeConfig(t, home, map[string]ServerConfig{"fixture": cfg})
	tools, e = m.ListTools(context.Background(), "fixture")
	if e != nil || len(tools) != 0 {
		t.Fatalf("explicit deny-all policy lost: %+v %v", tools, e)
	}
	_, e = m.CallTool(context.Background(), "fixture", "second", nil)
	kind(t, e, "PermissionError")
	cfg.Disabled = true
	writeConfig(t, home, map[string]ServerConfig{"fixture": cfg})
	_, e = m.ListTools(context.Background(), "fixture")
	kind(t, e, "PermissionError")
}
func TestHTTPCompleteDiscoveryFailuresAndNoRetries(t *testing.T) {
	for _, mode := range []string{"good", "loop", "error", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			s := fixtureServer()
			var calls atomic.Int32
			s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
				return func(ctx context.Context, method string, r sdk.Request) (sdk.Result, error) {
					if method == "tools/call" {
						calls.Add(1)
					}
					if method == "tools/list" {
						switch mode {
						case "loop":
							return &sdk.ListToolsResult{Tools: []*sdk.Tool{}, NextCursor: "same"}, nil
						case "error":
							if r.GetParams().(*sdk.ListToolsParams).Cursor != "" {
								return nil, errors.New("provider leaked token")
							}
							return &sdk.ListToolsResult{Tools: []*sdk.Tool{{Name: "first", InputSchema: map[string]any{"type": "object"}}}, NextCursor: "next"}, nil
						case "duplicate":
							return &sdk.ListToolsResult{Tools: []*sdk.Tool{{Name: "same", InputSchema: map[string]any{"type": "object"}}, {Name: "same", InputSchema: map[string]any{"type": "object"}}}}, nil
						}
					}
					return next(ctx, method, r)
				}
			})
			ts := httpFixture(t, s)
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"http": {Transport: "http", URL: ts.URL}})
			tools, e := m.ListTools(context.Background(), "http")
			if mode != "good" {
				kind(t, e, "McpDiscoveryError")
				if tools != nil {
					t.Fatal("partial inventory published")
				}
				if strings.Contains(e.Error(), "provider leaked") {
					t.Fatal("error not redacted")
				}
				return
			}
			if e != nil || len(tools) != 5 {
				t.Fatalf("tools=%d error=%v", len(tools), e)
			}
			_, e = m.CallTool(context.Background(), "http", "fail", nil)
			kind(t, e, "McpToolError")
			if calls.Load() != 1 {
				t.Fatalf("tool retried %d", calls.Load())
			}
			conns, e := m.ListConnections(context.Background(), true)
			if e != nil || len(conns) != 1 || conns[0].VerifiedAt == "" {
				t.Fatalf("connections %+v %v", conns, e)
			}
		})
	}
}
func TestCancellationPerConnectionAndNoRetry(t *testing.T) {
	s := fixtureServer()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	var calls atomic.Int32
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, r sdk.Request) (sdk.Result, error) {
			if method == "tools/call" && r.GetParams().(*sdk.CallToolParamsRaw).Name == "slow" {
				calls.Add(1)
				close(started)
				defer close(cancelled)
			}
			return next(ctx, method, r)
		}
	})
	ts := httpFixture(t, s)
	other := httpFixture(t, fixtureServer())
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"one": {Transport: "http", URL: ts.URL}, "two": {Transport: "http", URL: other.URL}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, e := m.CallTool(ctx, "one", "slow", nil); done <- e }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not start")
	}
	waitCtx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	_, e := m.ListTools(waitCtx, "one")
	kind(t, e, "McpCancelled")
	// A blocked connection must not hold the manager's global lock.
	otherCtx, stopOther := context.WithTimeout(context.Background(), time.Second)
	defer stopOther()
	if _, e = m.ListTools(otherCtx, "two"); e != nil {
		t.Fatalf("other connection blocked: %v", e)
	}
	cancel()
	select {
	case e = <-done:
		kind(t, e, "McpCancelled")
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not return")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("server cancellation not delivered")
	}
	if calls.Load() != 1 {
		t.Fatal("cancelled write retried")
	}
}
func TestCatalogBoundsPermissionsAndCredentials(t *testing.T) {
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{})
	page, e := m.ListPlugins(context.Background(), "", 50, "")
	if e != nil || len(page.Plugins) != 0 || page.Scope != "owner_configured" {
		t.Fatalf("invented catalog %+v %v", page, e)
	}
	s := httpFixture(t, fixtureServer())
	servers := map[string]ServerConfig{}
	for i := 0; i < 10; i++ {
		servers[fmt.Sprintf("s%02d", i)] = ServerConfig{Transport: "http", URL: s.URL}
	}
	writeConfig(t, home, servers)
	page, e = m.ListPlugins(context.Background(), "", 3, "")
	if e != nil || len(page.Plugins) != 3 || page.NextCursor == nil {
		t.Fatalf("page %+v %v", page, e)
	}
	page2, e := m.ListPlugins(context.Background(), "", 3, *page.NextCursor)
	if e != nil || page2.Plugins[0].ID == page.Plugins[0].ID {
		t.Fatal("catalog cursor failed")
	}
	found, e := m.SearchTools(context.Background(), "echo", "", 20)
	if e != nil || len(found.Searched) != 8 || !found.Truncated {
		t.Fatalf("bound %+v %v", found, e)
	}
	cfg := servers["s00"]
	cfg.CredentialRef = "private"
	servers["s00"] = cfg
	writeConfig(t, home, servers)
	_, e = m.ListTools(context.Background(), "s00")
	kind(t, e, "McpCredentialsUnavailable")
	if e = m.SaveCredential("private", Credential{Headers: map[string]string{"Authorization": "Bearer top-secret"}}); e != nil {
		t.Fatal(e)
	}
	info, e := os.Stat(m.credentialPath("private"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential not 0600")
	}
	if e = os.Chmod(m.credentialPath("private"), 0644); e != nil {
		t.Fatal(e)
	}
	_, e = m.ListTools(context.Background(), "s00")
	kind(t, e, "McpCredentialsUnavailable")
	if e = m.SaveCredential("../escape", Credential{}); e == nil {
		t.Fatal("credential traversal allowed")
	}
}
