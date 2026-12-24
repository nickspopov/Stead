package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// What a server says its tool does.
const (
	EffectReads   = "reads"
	EffectChanges = "changes"
)

// effect is "" when the server does not say. The SDK reads a missing
// readOnlyHint as false, so false counts only beside another hint about writes.
func effect(a *sdk.ToolAnnotations) string {
	switch {
	case a == nil:
		return ""
	case a.ReadOnlyHint:
		return EffectReads
	case a.DestructiveHint != nil || a.IdempotentHint:
		return EffectChanges
	}
	return ""
}

// Group is the part of a tool name before its first dot, or "".
func Group(tool string) string {
	group, _, found := strings.Cut(tool, ".")
	if !found {
		return ""
	}
	return group
}

// countOn is how many of the listed tools cfg lets through.
func (s *connection) countOn(cfg ServerConfig) (on int) {
	for _, t := range s.listed() {
		if allowed(cfg, t.Name) {
			on++
		}
	}
	return on
}

// OwnerTool is a tool as the owner sees it, also when it is off.
type OwnerTool struct {
	Tool
	Group string
	On    bool
	// New: the owner has chosen on this server, but not about this tool.
	New bool
}

// Inventory is every tool of a server; Revision stands for the choices and the
// names in it.
type Inventory struct {
	Tools    []OwnerTool
	Revision string
}

// OwnerTools lists all tools of a server, with those that are off. It contacts
// the server, unless a call is running there and the tools are known.
func (m *Manager) OwnerTools(ctx context.Context, id string) (Inventory, error) {
	s, cfg, e := m.stateRef(id)
	if e != nil {
		return Inventory{}, e
	}
	ctx, cancel := bounded(ctx, cfg)
	defer cancel()
	if len(s.gate) > 0 || s.listed() == nil {
		if s, cfg, e = m.state(ctx, id); e != nil {
			return Inventory{}, e
		}
		_, e = m.tools(ctx, s, cfg)
		release(s)
		if e != nil {
			return Inventory{}, e
		}
	}
	m.configMu.Lock()
	defer m.configMu.Unlock()
	if cfg, e = m.current(s, id); e != nil {
		return Inventory{}, e
	}
	tools := s.listed()
	out := Inventory{Tools: []OwnerTool{}, Revision: m.revision(id, cfg, tools)}
	for _, t := range tools {
		out.Tools = append(out.Tools, OwnerTool{Tool: t, Group: Group(t.Name), On: allowed(cfg, t.Name), New: cfg.isNew(t.Name)})
	}
	return out, nil
}

// isNew: a choice names every tool known then in one of the two lists. A list
// of allowed tools alone was written by hand and says nothing about the others.
func (c ServerConfig) isNew(tool string) bool {
	named := func(list []string) bool { return slices.Contains(list, tool) || slices.Contains(list, "*") }
	return c.EnabledTools != nil && c.DisabledTools != nil && !named(c.EnabledTools) && !named(c.DisabledTools)
}

// revision changes with every switch of the server, with a change of its
// choices or connection by hand and, when tools are given, with their names. It
// needs configMu.
func (m *Manager) revision(id string, cfg ServerConfig, tools []Tool) string {
	names := []string{}
	for _, t := range tools {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	b, _ := json.Marshal([]any{m.nonce, id, m.switched[id], cfg.fingerprint(), cfg.Disabled, cfg.EnabledTools, cfg.DisabledTools, names})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// Switch turns one tool, one group of tools or, with neither, the server on or
// off. Revision is that of the Connection or Inventory the owner has seen.
type Switch struct {
	Connection, Tool, Group string
	On                      bool
	Revision                string
}

// Switch writes the owner's choice to mcp.json. Checking the revision, writing
// and moving the revision on are one step, so a repeated request cannot apply
// twice. A call that runs meanwhile ends normally; the next one is refused.
func (m *Manager) Switch(w Switch) error {
	m.configMu.Lock()
	defer m.configMu.Unlock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return failure("McpUnavailable", "MCP manager is closed")
	}
	before, e := os.ReadFile(m.configPath())
	if e != nil {
		return failure("McpConfigError", "cannot read MCP configuration")
	}
	c, e := m.adopt(before)
	if e != nil {
		return e
	}
	cfg, ok := c.MCPServers[w.Connection]
	if !ok {
		return failure("KeyError", "unknown connection")
	}
	var tools []Tool
	server := w.Tool == "" && w.Group == ""
	if !server {
		m.mu.Lock()
		if s := m.states[w.Connection]; s != nil {
			tools = s.listed()
		}
		m.mu.Unlock()
	}
	if w.Revision != m.revision(w.Connection, cfg, tools) {
		return failure("McpConflict", "The choices or the tools have changed meanwhile.")
	}
	want := cfg
	var fields []member
	if server {
		want.Disabled = !w.On
		fields = []member{{"disabled", encode(want.Disabled)}}
	} else {
		if !slices.ContainsFunc(tools, func(t Tool) bool { return w.names(t.Name) }) {
			return failure("KeyError", "unknown tool or group")
		}
		if w.On && !slices.ContainsFunc(tools, func(t Tool) bool { return w.names(t.Name) && !t.broken }) {
			return failure("McpDiscoveryError", "the server describes this tool wrongly; it cannot be used")
		}
		want.EnabledTools, want.DisabledTools = cfg.choose(tools, w)
		fields = []member{{"enabledTools", encode(want.EnabledTools)}, {"disabledTools", encode(want.DisabledTools)}}
	}
	after, e := setFields(before, w.Connection, fields)
	if e != nil {
		return failure("McpConfigError", "cannot change MCP configuration")
	}
	// Read back what a start would read: a file with repeated keys must not end up meaning something else.
	var check Config
	if e = json.Unmarshal(after, &check); e != nil || !bytes.Equal(encode(check.MCPServers[w.Connection]), encode(want)) {
		return failure("McpConfigError", "cannot change MCP configuration; edit mcp.json by hand")
	}
	if e = replaceFile(m.configPath(), before, after); e != nil {
		return e
	}
	m.switched[w.Connection]++
	_, e = m.adopt(after)
	return e
}

func (w Switch) names(tool string) bool {
	return tool == w.Tool || (w.Group != "" && Group(tool) == w.Group)
}

// choose puts every known tool in one of the two lists, so that a tool on
// neither appeared later. Names that the server does not have now stay chosen,
// unless their group is turned off.
func (c ServerConfig) choose(tools []Tool, w Switch) (enabled, disabled []string) {
	enabled, disabled = []string{}, []string{}
	add := func(name string, on bool) {
		switch {
		case name == "*" || slices.Contains(enabled, name) || slices.Contains(disabled, name):
		case on:
			enabled = append(enabled, name)
		default:
			disabled = append(disabled, name)
		}
	}
	for _, t := range tools {
		if w.names(t.Name) {
			add(t.Name, w.On && !t.broken)
		} else {
			add(t.Name, allowed(c, t.Name))
		}
	}
	for _, name := range slices.Concat(c.EnabledTools, c.DisabledTools) {
		add(name, allowed(c, name) && (w.On || !w.names(name)))
	}
	return enabled, disabled
}

func encode(v any) json.RawMessage {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(v)
	return bytes.TrimSpace(b.Bytes())
}

// member is one key of a JSON object. mcp.json is edited as lists of members,
// so that unknown keys and the order of all keys stay.
type member struct {
	key   string
	value json.RawMessage
}

func members(object []byte) ([]member, error) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	if t, e := decoder.Token(); e != nil || t != json.Delim('{') {
		return nil, failure("McpConfigError", "not an object")
	}
	var out []member
	for decoder.More() {
		key, e := decoder.Token()
		if e != nil {
			return nil, e
		}
		m := member{key: key.(string)}
		if e = decoder.Decode(&m.value); e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	return out, nil
}

func object(list []member) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(encode(m.key))
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// setFields sets fields of one server. As in decoding, the case of a field name
// does not matter and the last of repeated keys counts.
func setFields(config []byte, id string, fields []member) ([]byte, error) {
	top, e := members(config)
	if e != nil {
		return nil, e
	}
	i := lastKey(top, "mcpServers")
	if i < 0 {
		return nil, failure("McpConfigError", "no servers")
	}
	servers, e := members(top[i].value)
	if e != nil {
		return nil, e
	}
	at := -1
	for n, s := range servers {
		if s.key == id {
			at = n
		}
	}
	if at < 0 {
		return nil, failure("McpConfigError", "no such server")
	}
	server, e := members(servers[at].value)
	if e != nil {
		return nil, e
	}
	for _, f := range fields {
		if n := lastKey(server, f.key); n < 0 {
			server = append(server, f)
		} else {
			server[n].value = f.value
		}
	}
	servers[at].value = object(server)
	top[i].value = object(servers)
	var out bytes.Buffer
	if e = json.Indent(&out, object(top), "", "  "); e != nil {
		return nil, e
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func lastKey(list []member, key string) int {
	at := -1
	for n, m := range list {
		if strings.EqualFold(m.key, key) {
			at = n
		}
	}
	return at
}

// replaceFile swaps the content before for after in one rename. It keeps the
// file's mode and, when path is a symlink, the link.
func replaceFile(path string, before, after []byte) error {
	failed := failure("McpConfigError", "cannot save MCP configuration")
	path, e := filepath.EvalSymlinks(path)
	if e != nil {
		return failed
	}
	info, e := os.Stat(path)
	if e != nil {
		return failed
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".mcp-*.json")
	if e != nil {
		return failed
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(info.Mode().Perm()); e == nil {
		_, e = f.Write(after)
	}
	if e == nil {
		e = f.Sync()
	}
	if closed := f.Close(); e == nil {
		e = closed
	}
	if e != nil {
		return failed
	}
	// Stead is not the only one who edits this file.
	if now, e := os.ReadFile(path); e != nil || !bytes.Equal(now, before) {
		return failure("McpConflict", "The file mcp.json has changed meanwhile.")
	}
	if os.Rename(f.Name(), path) != nil {
		return failed
	}
	return nil
}
