package mcp

import (
	"context"
	"errors"
	"os"
	"strings"
)

type Plugin struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Description      string   `json:"description,omitempty"`
	ConnectionStatus string   `json:"connectionStatus"`
	Connectable      bool     `json:"connectable"`
	ConnectionIDs    []string `json:"connectionIds"`
	SetupHint        string   `json:"setupHint,omitempty"`
	VerifiedAt       string   `json:"verifiedAt,omitempty"`
	ToolCount        int      `json:"toolCount,omitempty"`
	Source           string   `json:"source,omitempty"`
	Unverified       bool     `json:"unverified,omitempty"`
	Version          string   `json:"version,omitempty"`
	WebsiteURL       string   `json:"websiteUrl,omitempty"`
	Error            *Error   `json:"error,omitempty"`
}
type PluginPage struct {
	Plugins    []Plugin `json:"plugins"`
	NextCursor *string  `json:"nextCursor"`
	Scope      string   `json:"scope"`
	Truncated  bool     `json:"truncated,omitempty"`
}
type Connection struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	VerifiedAt   string `json:"verifiedAt"`
	ToolCount    int    `json:"toolCount"`
	ToolTotal    int    `json:"-"` // with the tools that are off; for the owner only
	Revision     string `json:"-"` // see Switch
	Status       string `json:"status"`
	Error        *Error `json:"error,omitempty"`
}

func (m *Manager) plugins(ctx context.Context) ([]Plugin, error) {
	cfg, e := m.readConfig()
	if e != nil {
		return nil, e
	}
	out := []Plugin{}
	for _, id := range sortedIDs(cfg) {
		c := cfg.MCPServers[id]
		name := c.Name
		if name == "" {
			name = id
		}
		p := Plugin{ID: id, Name: name, Description: c.Description, ConnectionIDs: []string{}, ConnectionStatus: "not_connected", Connectable: true, SetupHint: "Ask the owner to run MCP login/setup; agents cannot connect services"}
		if c.Disabled {
			p.ConnectionStatus = "disabled"
			p.Connectable = false
		} else if c.CredentialRef != "" {
			if _, e := os.Stat(m.credentialPath(c.CredentialRef)); e == nil {
				p.ConnectionStatus = "pending"
			} else {
				p.ConnectionStatus = "setup_required"
			}
		}
		m.mu.Lock()
		s := m.states[id]
		m.mu.Unlock()
		if s != nil && !c.Disabled {
			// Short metadata lock only: never wait behind a running remote tool.
			meta := s.snapshot()
			if s.configFingerprint == c.fingerprint() {
				if meta.VerifiedAt != "" {
					p.ConnectionStatus = "connected"
					p.ConnectionIDs = []string{id}
					p.VerifiedAt = meta.VerifiedAt
					p.ToolCount, _ = s.counts(c)
					p.SetupHint = ""
				} else if meta.Error != nil {
					p.ConnectionStatus = "error"
					p.Error = meta.Error
					p.SetupHint = "Connection verification failed; check owner setup"
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}
func clamp(n, def, max int) int {
	if n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

// ListPlugins lists configured entries and an explicitly enabled public registry.
func (m *Manager) ListPlugins(ctx context.Context, status string, limit int, cursor string) (PluginPage, error) {
	return m.catalogPage(ctx, status, "", clamp(limit, 50, 100), cursor)
}
func (m *Manager) SearchPlugins(ctx context.Context, query string, limit int) (PluginPage, error) {
	return m.catalogPage(ctx, "", query, clamp(limit, 10, 100), "")
}

// ListConnections lists the configured servers. With verify it contacts each
// one in turn; without, it says at once what is already known.
func (m *Manager) ListConnections(ctx context.Context, verify bool) ([]Connection, error) {
	m.configMu.Lock()
	cfg, e := m.load()
	revisions := map[string]string{}
	for id, c := range cfg.MCPServers {
		revisions[id] = m.revision(id, c, nil)
	}
	m.configMu.Unlock()
	if e != nil {
		return nil, e
	}
	out := []Connection{}
	for _, id := range sortedIDs(cfg) {
		row := m.connectionRow(ctx, id, cfg.MCPServers[id], verify)
		row.Revision = revisions[id]
		if verify && ctx.Err() != nil {
			return nil, failure("McpCancelled", "connection verification cancelled")
		}
		out = append(out, row)
	}
	return out, nil
}

func (m *Manager) connectionRow(ctx context.Context, id string, c ServerConfig, verify bool) Connection {
	row := Connection{ConnectionID: id, Name: c.Name, Status: "pending"}
	if row.Name == "" {
		row.Name = id
	}
	if c.Disabled {
		row.Status = "disabled"
		return row
	}
	s, server, err := m.stateRef(id)
	if err != nil {
		row.Status = "error"
		if !errors.As(err, &row.Error) {
			row.Error = &Error{Kind: "McpConnectionError", Message: "connection verification unavailable"}
		}
		return row
	}
	if verify {
		select {
		case <-s.gate:
			// Verify with the inventory Stead depends on; ping is not universally implemented.
			bounded, cancel := bounded(ctx, server)
			_, _ = m.tools(bounded, s, server)
			cancel()
			release(s)
		default: // a running call: say what is known
		}
	}
	meta := s.snapshot()
	row.VerifiedAt, row.Error = meta.VerifiedAt, meta.Error
	if meta.VerifiedAt != "" {
		row.Status = "connected"
		row.ToolCount, row.ToolTotal = s.counts(server)
	} else if meta.Error != nil {
		row.Status = "error"
	}
	return row
}

type ToolMatch struct {
	ConnectionID string `json:"connectionId"`
	Tool         Tool   `json:"tool"`
}
type Unavailable struct {
	ConnectionID string `json:"connectionId"`
	Error        string `json:"error"`
}
type ToolSearch struct {
	Tools       []ToolMatch   `json:"tools"`
	Searched    []string      `json:"searched"`
	Unavailable []Unavailable `json:"unavailable"`
	Truncated   bool          `json:"truncated"`
}

func (m *Manager) SearchTools(ctx context.Context, query, id string, limit int) (ToolSearch, error) {
	out := ToolSearch{Tools: []ToolMatch{}, Searched: []string{}, Unavailable: []Unavailable{}}
	ids := []string{id}
	if id == "" {
		c, e := m.readConfig()
		if e != nil {
			return out, e
		}
		ids = []string{}
		for _, key := range sortedIDs(c) {
			if !c.MCPServers[key].Disabled {
				ids = append(ids, key)
			}
		}
		if len(ids) > 8 {
			out.Truncated = true
			ids = ids[:8]
		}
	}
	query = strings.ToLower(query)
	limit = clamp(limit, 20, 100)
	for _, key := range ids {
		ts, e := m.ListTools(ctx, key)
		if e != nil {
			if id != "" {
				return out, e
			}
			out.Unavailable = append(out.Unavailable, Unavailable{key, "tool discovery unavailable; check owner connection setup"})
			continue
		}
		out.Searched = append(out.Searched, key)
		for _, t := range ts {
			if strings.Contains(strings.ToLower(t.Name+" "+t.Description), query) {
				if len(out.Tools) < limit {
					out.Tools = append(out.Tools, ToolMatch{key, t})
				} else {
					out.Truncated = true
				}
			}
		}
	}
	return out, nil
}
