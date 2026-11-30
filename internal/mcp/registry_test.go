package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func writeCatalogConfig(t *testing.T, home, url string, servers map[string]ServerConfig) {
	t.Helper()
	b, _ := json.Marshal(Config{MCPServers: servers, Catalog: &CatalogConfig{URL: url}})
	if e := os.WriteFile(filepath.Join(home, "mcp.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
}
func TestPublicRegistryOptInPaginationAndNoConnections(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("credentials sent to public registry")
		}
		if r.URL.Query().Get("version") != "latest" {
			t.Error("latest version filter missing")
		}
		q := r.URL.Query()
		cursor := q.Get("cursor")
		name, next := "org.example/first", "cursor-two"
		if cursor != "" {
			name = "org.example/second"
			next = ""
		}
		if query := q.Get("search"); query != "" && query != "example" {
			t.Errorf("query not preserved %q", query)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{map[string]any{"server": map[string]any{"name": name, "version": "1.0", "description": "public metadata", "title": "Example"}}}, "metadata": map[string]any{"nextCursor": next}})
	}))
	defer ts.Close()
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{})
	page, e := m.ListPlugins(context.Background(), "", 50, "")
	if e != nil || len(page.Plugins) != 0 || requests.Load() != 0 {
		t.Fatal("catalog network without owner opt-in")
	}
	writeCatalogConfig(t, home, ts.URL, map[string]ServerConfig{"local": {Transport: "http", URL: ts.URL, Disabled: true}})
	page, e = m.ListPlugins(context.Background(), "", 1, "")
	if e != nil || len(page.Plugins) != 1 || page.Plugins[0].ID != "local" || page.NextCursor == nil || requests.Load() != 0 {
		t.Fatalf("configured first %+v %v", page, e)
	}
	page, e = m.ListPlugins(context.Background(), "", 1, *page.NextCursor)
	if e != nil || page.NextCursor == nil || page.Scope != "owner_configured_and_public_registry" {
		t.Fatalf("public first %+v %v", page, e)
	}
	p := page.Plugins[0]
	if p.ConnectionStatus != "setup_required" || p.Connectable || !p.Unverified || len(p.ConnectionIDs) != 0 || p.Source != "public_registry" {
		t.Fatalf("public entry falsely dispatchable %+v", p)
	}
	page, e = m.ListPlugins(context.Background(), "", 1, *page.NextCursor)
	if e != nil || page.NextCursor != nil || page.Plugins[0].ID != "registry:org.example/second" {
		t.Fatalf("public second %+v %v", page, e)
	}
	page, e = m.SearchPlugins(context.Background(), "example", 1)
	if e != nil || page.NextCursor == nil {
		t.Fatalf("search %+v %v", page, e)
	}
	page, e = m.ListPlugins(context.Background(), "", 1, *page.NextCursor)
	if e != nil || page.NextCursor != nil {
		t.Fatalf("search pagination %+v %v", page, e)
	}
	before := requests.Load()
	page, e = m.ListPlugins(context.Background(), "connected", 10, "")
	if e != nil || len(page.Plugins) != 0 || requests.Load() != before {
		t.Fatal("connected filter contacted registry")
	}
	_, e = m.ListTools(context.Background(), "registry:org.example/first")
	kind(t, e, "KeyError")
}
func TestPublicRegistryFailsClosedAndBounded(t *testing.T) {
	for _, mode := range []string{"loop", "error", "malformed", "oversized", "duplicate", "overlimit"} {
		t.Run(mode, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "error" {
					http.Error(w, "private-server-diagnostic", 500)
					return
				}
				if mode == "malformed" {
					w.Write([]byte(`{"servers":[]}`))
					return
				}
				if mode == "oversized" {
					w.Write([]byte(strings.Repeat("x", maxRegistryBody+1)))
					return
				}
				server := map[string]any{"server": map[string]any{"name": "org.example/test", "version": "1"}}
				servers := []any{server}
				if mode == "duplicate" || mode == "overlimit" {
					servers = append(servers, server)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"servers": servers, "metadata": map[string]any{"nextCursor": "repeat"}})
			}))
			defer ts.Close()
			m, home := newManager(t)
			writeCatalogConfig(t, home, ts.URL, nil)
			page, e := m.ListPlugins(context.Background(), "", 1, "")
			if mode == "loop" {
				if e != nil {
					t.Fatal(e)
				}
				page, e = m.ListPlugins(context.Background(), "", 1, *page.NextCursor)
			}
			kind(t, e, "McpDiscoveryError")
			if len(page.Plugins) != 0 {
				t.Fatal("partial public page published")
			}
			if strings.Contains(e.Error(), "private-server") {
				t.Fatal("registry error leaked")
			}
		})
	}
}
