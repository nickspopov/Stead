package mcp

import (
	"context"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConnectionInventoryIncludesUnavailableConfiguredRows(t *testing.T) {
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private-server-token", http.StatusBadGateway)
	}))
	defer failed.Close()
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"broken": {Transport: "http", URL: failed.URL}, "credentials": {Transport: "http", URL: failed.URL, CredentialRef: "missing"}, "disabled": {Transport: "http", URL: failed.URL, Disabled: true}})
	rows, e := m.ListConnections(context.Background(), true)
	if e != nil || len(rows) != 3 {
		t.Fatalf("configured failures silently omitted: %+v %v", rows, e)
	}
	for _, row := range rows {
		if row.ConnectionID == "disabled" {
			if row.Status != "disabled" {
				t.Fatal("disabled status missing")
			}
			continue
		}
		if row.Status != "error" || row.Error == nil || row.Error.Kind == "" || strings.Contains(row.Error.Error(), "private-server-token") {
			t.Fatalf("unsafe/untyped row %+v", row)
		}
	}
	ps, e := m.ListPlugins(context.Background(), "error", 20, "")
	if e != nil || len(ps.Plugins) != 1 || ps.Plugins[0].ID != "broken" {
		t.Fatalf("failed handshake not visible in catalog: %+v %v", ps, e)
	}
}
func TestCatalogAndConnectionsDoNotWaitBehindRemoteTool(t *testing.T) {
	s := fixtureServer()
	started := make(chan struct{})
	unblock := make(chan struct{})
	s.AddTool(&sdk.Tool{Name: "blocking", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		close(started)
		<-unblock
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "done"}}}, nil
	})
	ts := httpFixture(t, s)
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"fixture": {Transport: "http", URL: ts.URL}})
	done := make(chan error, 1)
	go func() { _, e := m.CallTool(context.Background(), "fixture", "blocking", nil); done <- e }()
	defer func() { close(unblock); <-done }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("remote tool did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	ps, e := m.ListPlugins(ctx, "", 20, "")
	if e != nil || len(ps.Plugins) != 1 || ps.Plugins[0].ConnectionStatus != "connected" {
		t.Fatalf("catalog waited behind call: %+v %v", ps, e)
	}
	rows, e := m.ListConnections(ctx, true)
	if e != nil || len(rows) != 1 || rows[0].Status != "connected" {
		t.Fatalf("connections waited behind call: %+v %v", rows, e)
	}
}
