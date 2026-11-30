package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxRegistryBody = 4 << 20
const maxRegistryPages = 1000

type registryCursor struct {
	Local         int      `json:"local"`
	Remote        string   `json:"remote,omitempty"`
	RemoteStarted bool     `json:"remoteStarted,omitempty"`
	Seen          []string `json:"seen,omitempty"`
	Source        [32]byte `json:"source"`
	Status        string   `json:"status,omitempty"`
	Query         string   `json:"query,omitempty"`
}

func encodeCursor(c registryCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}
func cursorError() error {
	return failure("McpDiscoveryError", "invalid, stale or repeated public catalog cursor")
}
func (m *Manager) catalogPage(ctx context.Context, status, query string, limit int, rawCursor string) (PluginPage, error) {
	out := PluginPage{Plugins: []Plugin{}, Scope: "owner_configured"}
	cfg, e := m.readConfig()
	if e != nil {
		return out, e
	}
	local, e := m.plugins(ctx)
	if e != nil {
		return out, e
	}
	query = strings.TrimSpace(strings.ToLower(query))
	source := ""
	if cfg.Catalog != nil {
		source = cfg.Catalog.URL
		out.Scope = "owner_configured_and_public_registry"
	}
	cur := registryCursor{Source: sha256.Sum256([]byte(source)), Status: status, Query: query}
	if rawCursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(rawCursor)
		if e != nil || len(b) > 256<<10 || json.Unmarshal(b, &cur) != nil || cur.Source != sha256.Sum256([]byte(source)) || cur.Status != status || cur.Local < 0 || len(cur.Seen) > maxRegistryPages {
			return out, cursorError()
		}
		query = cur.Query
	}
	filtered := []Plugin{}
	for _, p := range local {
		if (status == "" || p.ConnectionStatus == status) && strings.Contains(strings.ToLower(p.ID+" "+p.Name+" "+p.Description), query) {
			p.Source = "owner_configured"
			filtered = append(filtered, p)
		}
	}
	if cur.Local > len(filtered) {
		return out, cursorError()
	}
	for cur.Local < len(filtered) && len(out.Plugins) < limit {
		out.Plugins = append(out.Plugins, filtered[cur.Local])
		cur.Local++
	}
	remoteEligible := source != "" && (status == "" || status == "setup_required")
	if cur.Local < len(filtered) {
		next := encodeCursor(cur)
		out.NextCursor = &next
		out.Truncated = true
		return out, nil
	}
	if !remoteEligible {
		return out, nil
	}
	if len(out.Plugins) == limit && !cur.RemoteStarted {
		next := encodeCursor(cur)
		out.NextCursor = &next
		out.Truncated = true
		return out, nil
	}
	if cur.RemoteStarted && cur.Remote == "" {
		return out, nil
	}
	// One bounded registry page per call; public catalog browsing is not tool discovery.
	plugins, next, e := fetchRegistry(ctx, source, query, limit-len(out.Plugins), cur.Remote)
	if e != nil {
		return PluginPage{}, e
	}
	cur.RemoteStarted = true
	if next != "" {
		if next == cur.Remote || len(cur.Seen) >= maxRegistryPages {
			return PluginPage{}, cursorError()
		}
		for _, seen := range cur.Seen {
			if next == seen {
				return PluginPage{}, cursorError()
			}
		}
		cur.Seen = append(cur.Seen, next)
	}
	cur.Remote = next
	out.Plugins = append(out.Plugins, plugins...)
	if next != "" {
		encoded := encodeCursor(cur)
		out.NextCursor = &encoded
		out.Truncated = true
	}
	return out, nil
}
func fetchRegistry(ctx context.Context, source, query string, limit int, cursor string) ([]Plugin, string, error) {
	if query != "" && len([]rune(query)) < 3 {
		return nil, "", failure("McpConfigError", "public registry search requires at least 3 characters")
	}
	u, e := url.Parse(source)
	if e != nil {
		return nil, "", failure("McpConfigError", "invalid public catalog URL")
	}
	q := u.Query()
	q.Set("limit", strconv.Itoa(limit))
	q.Set("version", "latest")
	q.Del("include_deleted")
	if query != "" {
		q.Set("search", query)
	} else {
		q.Del("search")
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	} else {
		q.Del("cursor")
	}
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, "", failure("McpDiscoveryError", "cannot request public catalog")
	}
	req.Header.Set("Accept", "application/json")
	// Deliberately no connection transport, headers, token source or credential access.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return nil, "", failure("McpDiscoveryError", "public catalog unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", failure("McpDiscoveryError", "public catalog returned an unsuccessful response")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, maxRegistryBody+1))
	if e != nil || len(b) > maxRegistryBody {
		return nil, "", failure("McpDiscoveryError", "public catalog response exceeds size bound")
	}
	var page struct {
		Servers *[]struct {
			Server struct{ Name, Title, Description, Version, WebsiteURL string } `json:"server"`
		} `json:"servers"`
		Metadata *struct {
			NextCursor string `json:"nextCursor"`
		} `json:"metadata"`
	}
	if json.Unmarshal(b, &page) != nil || page.Servers == nil || page.Metadata == nil || len(*page.Servers) > limit {
		return nil, "", failure("McpDiscoveryError", "invalid public catalog response")
	}
	out := []Plugin{}
	seen := map[string]bool{}
	for _, entry := range *page.Servers {
		s := entry.Server
		if s.Name == "" || s.Version == "" || seen[s.Name] {
			return nil, "", failure("McpDiscoveryError", "invalid or duplicate public catalog entry")
		}
		seen[s.Name] = true
		name := s.Title
		if name == "" {
			name = s.Name
		}
		website := ""
		if safeURL(s.WebsiteURL) {
			website = s.WebsiteURL
		}
		out = append(out, Plugin{ID: "registry:" + s.Name, Name: name, Description: s.Description, Version: s.Version, WebsiteURL: website, Source: "public_registry", Unverified: true, ConnectionStatus: "setup_required", ConnectionIDs: []string{}, Connectable: false, SetupHint: "Public registry metadata only; owner must vet this server and add an explicit connection before login or use"})
	}
	return out, page.Metadata.NextCursor, nil
}
