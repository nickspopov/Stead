package mcp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// statusFixture refuses ping and the "second" tool with JSON-RPC errors and drops the HTTP
// exchange for the "blocked" tool, so the three outcomes can be told apart.
func statusFixture(t *testing.T) (*Manager, *atomic.Int32) {
	t.Helper()
	var inits atomic.Int32
	s := fixtureServer()
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			switch method {
			case "initialize":
				inits.Add(1)
			case "ping":
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "private-ping-detail"}
			case "tools/call":
				if req.(*sdk.CallToolRequest).Params.Name == "second" {
					return nil, &jsonrpc.Error{Code: transportRejected, Message: "private-refusal-detail"}
				}
			}
			return next(ctx, method, req)
		}
	})
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte(`"tools/call"`)) && bytes.Contains(b, []byte(`"blocked"`)) {
			http.Error(w, "private-transport-detail", http.StatusBadGateway)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"fixture": {Transport: "http", URL: ts.URL}})
	return m, &inits
}

func connectionRow(t *testing.T, m *Manager) Connection {
	t.Helper()
	rows, e := m.ListConnections(context.Background(), true)
	if e != nil || len(rows) != 1 {
		t.Fatalf("connections %+v %v", rows, e)
	}
	if rows[0].Error != nil && strings.Contains(rows[0].Error.Error(), "private") {
		t.Fatalf("raw diagnostic leaked: %+v", rows[0])
	}
	return rows[0]
}

func pluginStatus(t *testing.T, m *Manager) Plugin {
	t.Helper()
	ps, e := m.ListPlugins(context.Background(), "", 10, "")
	if e != nil || len(ps.Plugins) != 1 {
		t.Fatalf("plugins %+v %v", ps, e)
	}
	return ps.Plugins[0]
}

func TestConnectionsVerifyWithoutPingAndKeepSession(t *testing.T) {
	m, inits := statusFixture(t)
	first := connectionRow(t, m)
	if first.Status != "connected" || first.ToolCount != 5 || first.Error != nil {
		t.Fatalf("server without ping reported unusable: %+v", first)
	}
	s, _, err := m.stateRef("fixture")
	if err != nil {
		t.Fatal(err)
	}
	s.metaMu.Lock()
	s.metadata.VerifiedAt = "2000-01-01T00:00:00Z"
	s.metaMu.Unlock()
	if _, e := m.CallTool(context.Background(), "fixture", "echo", map[string]any{"text": "x"}); e != nil {
		t.Fatal(e)
	}
	if p := pluginStatus(t, m); p.ConnectionStatus != "connected" || p.VerifiedAt == "2000-01-01T00:00:00Z" || p.VerifiedAt == "" {
		t.Fatalf("successful call did not refresh verification: %+v -> %+v", first, p)
	}
	if again := connectionRow(t, m); again.Status != "connected" || inits.Load() != 1 {
		t.Fatalf("verification reconnected: %+v inits=%d", again, inits.Load())
	}
}

func TestCancelledDiscoveryIsNotAConnectionFailure(t *testing.T) {
	m, _ := statusFixture(t)
	s, cfg, err := m.state(context.Background(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer release(s)
	if err := m.connect(context.Background(), s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.tools(ctx, s, cfg); err == nil || s.snapshot().Error != nil {
		t.Fatalf("cancelled discovery: %v, state %+v", err, s.snapshot())
	}
}

func TestToolRefusalIsNotConnectionFailure(t *testing.T) {
	m, inits := statusFixture(t)
	_, e := m.CallTool(context.Background(), "fixture", "second", nil)
	kind(t, e, "McpToolError")
	if strings.Contains(e.Error(), "private") {
		t.Fatalf("raw diagnostic leaked: %v", e)
	}
	if p := pluginStatus(t, m); p.ConnectionStatus != "connected" || inits.Load() != 1 {
		t.Fatalf("refusal broke the session: %+v inits=%d", p, inits.Load())
	}
	_, e = m.CallTool(context.Background(), "fixture", "blocked", nil)
	kind(t, e, "McpToolError")
	p := pluginStatus(t, m)
	if p.ConnectionStatus != "error" || p.Error == nil || p.Error.Kind != "McpConnectionError" || strings.Contains(p.Error.Error(), "private") {
		t.Fatalf("connection loss not visible: %+v", p)
	}
	if row := connectionRow(t, m); row.Status != "connected" || inits.Load() != 2 {
		t.Fatalf("connection did not recover on verification: %+v inits=%d", row, inits.Load())
	}
}
