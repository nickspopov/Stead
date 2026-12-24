package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

type Manager struct {
	home string
	// configMu makes reading mcp.json with reconcile, and a switch's check with
	// its write, one step each. It is taken before mu and never held on a wait.
	configMu sync.Mutex
	// nonce and switched make every revision unique: a repeated switch is
	// refused after any other switch of that server, and after a restart.
	nonce    string
	switched map[string]int
	mu       sync.Mutex
	states   map[string]*connection
	closed   bool
	retiring sync.WaitGroup
}
type connection struct {
	gate              chan struct{}
	fingerprint       [32]byte
	configFingerprint [32]byte
	off               bool // disabled in mcp.json; guarded by Manager.mu
	session           *sdk.ClientSession
	metaMu            sync.RWMutex
	metadata          connectionMetadata
	inventory         []Tool // every tool as last listed, nil before; guarded by metaMu
	cred              Credential
	credMu            sync.Mutex
	abortMu           sync.Mutex
	abort             func() error
}

type connectionMetadata struct {
	VerifiedAt string
	Error      *Error
}

func (s *connection) snapshot() connectionMetadata {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.metadata
}

// listed is the last complete inventory; its tools are never modified.
func (s *connection) listed() []Tool {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.inventory
}
func (s *connection) setListed(tools []Tool) {
	s.metaMu.Lock()
	s.inventory = tools
	s.metaMu.Unlock()
}

// transportRejected is the code the SDK gives HTTP-level failures it wraps as JSON-RPC errors.
const transportRejected = -32005

func (s *connection) markVerified() {
	s.metaMu.Lock()
	s.metadata = connectionMetadata{VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
	s.metaMu.Unlock()
}
func (s *connection) setError(e error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	s.metadata.VerifiedAt = ""
	var safe *Error
	if errors.As(e, &safe) {
		copy := *safe
		s.metadata.Error = &copy
	} else {
		s.metadata.Error = &Error{Kind: "McpConnectionError", Message: "connection verification unavailable; check owner setup"}
	}
}
func (s *connection) stopStdio() {
	s.abortMu.Lock()
	abort := s.abort
	s.abortMu.Unlock()
	if abort != nil {
		_ = abort()
	}
}
func (s *connection) setAbort(abort func() error) {
	s.abortMu.Lock()
	s.abort = abort
	s.abortMu.Unlock()
}
func New(home string) *Manager {
	return &Manager{home: home, nonce: rand.Text(), switched: map[string]int{}, states: map[string]*connection{}}
}
func (m *Manager) Close() error {
	m.configMu.Lock() // a switch that has begun is written whole, and none begins later
	m.mu.Lock()
	m.closed = true
	states := m.states
	m.states = map[string]*connection{}
	m.mu.Unlock()
	m.configMu.Unlock()
	// Interrupt live stdio I/O before waiting for its operation gate.
	for _, s := range states {
		s.stopStdio()
	}
	for _, s := range states {
		<-s.gate
		if s.session != nil {
			_ = s.session.Close()
		}
		s.gate <- struct{}{}
	}
	m.retiring.Wait()
	return nil
}
func acquire(ctx context.Context, s *connection) error {
	select {
	case <-ctx.Done():
		return failure("McpCancelled", "operation cancelled")
	case <-s.gate:
		return nil
	}
}
func release(s *connection) { s.gate <- struct{}{} }

// state returns the connection with its gate held. Waiting for the gate can take
// as long as another call, so the configuration is read again after it.
func (m *Manager) state(ctx context.Context, id string) (*connection, ServerConfig, error) {
	s, c, e := m.stateRef(id)
	for e == nil {
		if e = acquire(ctx, s); e != nil {
			break
		}
		var now *connection
		if now, c, e = m.stateRef(id); e == nil && now == s {
			return s, c, nil
		}
		release(s)
		if e == nil && now.configFingerprint != s.configFingerprint {
			e = errReplaced // what waited for one service must not reach another
		}
		s = now
	}
	return nil, c, e
}

// permit refuses what the owner has switched off by now.
func (m *Manager) permit(s *connection, id, tool string) error {
	m.configMu.Lock()
	defer m.configMu.Unlock()
	cfg, e := m.current(s, id)
	if e == nil && !allowed(cfg, tool) {
		e = failure("PermissionError", "tool is excluded by owner policy")
	}
	return e
}

var errReplaced = failure("McpConnectionError", "the connection was configured anew meanwhile; nothing was called")

// current is the server's configuration now, if s is still what it describes.
// It needs configMu.
func (m *Manager) current(s *connection, id string) (ServerConfig, error) {
	c, e := m.load()
	if e != nil {
		return ServerConfig{}, e
	}
	cfg, ok := c.MCPServers[id]
	switch {
	case !ok:
		return cfg, failure("KeyError", "unknown connection")
	case cfg.Disabled:
		return cfg, failure("PermissionError", "connection is disabled")
	case cfg.fingerprint() != s.configFingerprint:
		return cfg, errReplaced
	}
	return cfg, nil
}

// stateRef reloads owner configuration and credentials without acquiring the
// network-operation gate. Callers must acquire before touching the session.
func (m *Manager) stateRef(id string) (*connection, ServerConfig, error) {
	m.configMu.Lock()
	defer m.configMu.Unlock()
	c, e := m.load()
	if e != nil {
		return nil, ServerConfig{}, e
	}
	cfg, ok := c.MCPServers[id]
	if !ok {
		return nil, cfg, failure("KeyError", "unknown connection")
	}
	if cfg.Disabled {
		return nil, cfg, failure("PermissionError", "connection is disabled")
	}
	cred, e := m.readCredential(cfg.CredentialRef)
	if e != nil {
		return nil, cfg, e
	}
	cfp := cfg.fingerprint()
	b, _ := json.Marshal([]any{cfp, cred})
	fp := sha256.Sum256(b)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, cfg, failure("McpUnavailable", "MCP manager is closed")
	}
	s := m.states[id]
	if s == nil || s.fingerprint != fp {
		if s != nil {
			m.retire(s)
		}
		s = &connection{gate: make(chan struct{}, 1), fingerprint: fp, configFingerprint: cfp, cred: cred}
		release(s)
		m.states[id] = s
	}
	m.mu.Unlock()
	return s, cfg, nil
}
func (s *connection) credentials() Credential {
	s.credMu.Lock()
	defer s.credMu.Unlock()
	return s.cred
}
func (s *connection) setCredential(c Credential) { s.credMu.Lock(); s.cred = c; s.credMu.Unlock() }

// retire is called under m.mu; it never waits for an active connection.
func (m *Manager) retire(s *connection) {
	m.retiring.Add(1)
	go func() { defer m.retiring.Done(); s.stopStdio(); <-s.gate; m.invalidate(s); release(s) }()
}

// drain closes a server that was switched off once its running call has ended.
// It is called under m.mu.
func (m *Manager) drain(s *connection) {
	m.retiring.Add(1)
	go func() {
		defer m.retiring.Done()
		<-s.gate
		m.mu.Lock()
		off := s.off
		m.mu.Unlock()
		if off {
			m.invalidate(s)
		}
		release(s)
	}()
}
func (m *Manager) reconcile(c Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.states {
		cfg, ok := c.MCPServers[id]
		if !ok || cfg.fingerprint() != s.configFingerprint {
			delete(m.states, id)
			m.retire(s)
			continue
		}
		if cfg.Disabled && !s.off {
			m.drain(s)
		}
		s.off = cfg.Disabled
	}
}
func bounded(ctx context.Context, cfg ServerConfig) (context.Context, context.CancelFunc) {
	ms := cfg.CallTimeoutMs
	if ms == 0 {
		ms = 60000
	}
	return context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
}
func clientOptions() *sdk.ClientOptions {
	return &sdk.ClientOptions{Capabilities: &sdk.ClientCapabilities{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true}}
}
func (m *Manager) connect(ctx context.Context, s *connection, cfg ServerConfig) error {
	if s.session != nil {
		return nil
	}
	var transport sdk.Transport
	if cfg.Transport == "stdio" {
		cmd := exec.Command(cfg.Command, cfg.Args...)
		cmd.Env = []string{}
		for k, v := range cfg.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		for k, v := range s.credentials().Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		owned := newOwnedStdio(cmd)
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return failure("McpUnavailable", "MCP manager is closed")
		}
		s.setAbort(owned.Close)
		m.mu.Unlock()
		transport = owned
	} else {
		transport = &sdk.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: m.httpClient(cfg, s), MaxRetries: -1, DisableStandaloneSSE: true}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "stead", Version: "2"}, clientOptions())
	session, e := client.Connect(ctx, transport, nil)
	if e != nil {
		s.stopStdio()
		if ctx.Err() != context.Canceled {
			s.setError(e)
		}
		var safe *Error
		if errors.As(e, &safe) {
			return safe
		}
		return failure("McpConnectionError", "MCP handshake failed; check owner connection setup")
	}
	s.session = session
	s.markVerified()
	return nil
}

type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	token   func(context.Context) (*oauth2.Token, error)
}

func (t *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header = r.Header.Clone()
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	if t.token != nil {
		tok, e := t.token(r.Context())
		if e != nil {
			return nil, e
		}
		tok.SetAuthHeader(req)
	}
	return t.base.RoundTrip(req)
}
func (m *Manager) httpClient(cfg ServerConfig, s *connection) *http.Client {
	cred := s.credentials()
	tr := &headerTransport{base: http.DefaultTransport, headers: cred.Headers}
	if cred.Token != nil {
		var tokenMu sync.Mutex
		tr.token = func(ctx context.Context) (*oauth2.Token, error) {
			tokenMu.Lock()
			defer tokenMu.Unlock()
			cred = s.credentials()
			tok := cred.Token
			if tok.Valid() {
				return tok, nil
			}
			if cred.OAuth == nil || tok.RefreshToken == "" {
				return nil, failure("McpCredentialsUnavailable", "token expired; use owner MCP login")
			}
			ctx = context.WithValue(ctx, oauth2.HTTPClient, tokenHTTPClient())
			next, e := cred.OAuth.TokenSource(ctx, tok).Token()
			if e != nil {
				return nil, failure("McpCredentialsUnavailable", "token refresh failed; use owner MCP login")
			}
			cred.Token = next
			if e = m.SaveCredential(cfg.CredentialRef, cred); e != nil {
				return nil, e
			}
			s.setCredential(cred)
			return next, nil
		}
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type Tool struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	InputSchema  any    `json:"inputSchema"`
	OutputSchema any    `json:"outputSchema,omitempty"`
	Annotations  any    `json:"annotations,omitempty"`
	Effect       string `json:"-"` // see effect; for the owner only
	broken       bool   // its schema is invalid, so it cannot be on
}

func allowed(cfg ServerConfig, name string) bool {
	for _, n := range cfg.DisabledTools {
		if n == name || n == "*" {
			return false
		}
	}
	if cfg.EnabledTools == nil {
		return true
	}
	for _, n := range cfg.EnabledTools {
		if n == name || n == "*" {
			return true
		}
	}
	return false
}
func cleanTool(t *sdk.Tool, c Credential) (Tool, error) {
	b, e := json.Marshal(t)
	if e != nil {
		return Tool{}, failure("McpDiscoveryError", "invalid tool schema")
	}
	var tool Tool
	if t.InputSchema == nil {
		return tool, failure("McpDiscoveryError", "missing tool input schema")
	}
	// Redact string values before re-encoding, so secrets containing quotes stay valid JSON.
	var v any
	if json.Unmarshal(b, &v) != nil {
		return tool, failure("McpDiscoveryError", "invalid tool schema")
	}
	v = cleanValue(v, c)
	b, _ = json.Marshal(v)
	e = json.Unmarshal(b, &tool)
	return tool, e
}
func cleanValue(v any, c Credential) any {
	switch x := v.(type) {
	case string:
		return scrub(x, c)
	case []any:
		for i := range x {
			x[i] = cleanValue(x[i], c)
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[scrub(k, c)] = cleanValue(y, c)
		}
		return out
	}
	return v
}
func (m *Manager) tools(ctx context.Context, s *connection, cfg ServerConfig) (_ []Tool, err error) {
	defer func() {
		if err != nil && ctx.Err() != context.Canceled {
			s.setError(err)
		}
	}()
	if e := m.connect(ctx, s, cfg); e != nil {
		return nil, e
	}
	// Refresh the inventory every time. Tools may change without notifications.
	out, all := []Tool{}, []Tool{}
	seen := map[string]bool{}
	names := map[string]bool{}
	cursor := ""
	for page := 0; page < 1000; page++ {
		res, e := s.session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if e != nil {
			m.invalidate(s)
			return nil, failure("McpDiscoveryError", "tool inventory could not be completed")
		}
		for _, t := range res.Tools {
			if t == nil || t.Name == "" || names[t.Name] {
				return nil, failure("McpDiscoveryError", "invalid or duplicate tool in inventory")
			}
			names[t.Name] = true
			if scrub(t.Name, s.credentials()) != t.Name {
				continue // it would carry a credential to clients and to mcp.json
			}
			on := allowed(cfg, t.Name)
			tool, e := cleanTool(t, s.credentials())
			if e != nil && on {
				return nil, failure("McpDiscoveryError", "invalid tool schema")
			}
			if on {
				out = append(out, tool)
			}
			// A broken tool that is off stays listed by name and breaks nothing.
			tool.Name, tool.Effect, tool.broken = t.Name, effect(t.Annotations), e != nil
			all = append(all, tool)
		}
		if res.NextCursor == "" {
			s.setListed(all)
			s.markVerified()
			return out, nil
		}
		if seen[res.NextCursor] {
			return nil, failure("McpDiscoveryError", "tool inventory pagination repeated a cursor")
		}
		seen[res.NextCursor] = true
		cursor = res.NextCursor
	}
	return nil, failure("McpDiscoveryError", "tool inventory exceeded page bound")
}
func (m *Manager) ListTools(ctx context.Context, id string) ([]Tool, error) {
	s, cfg, e := m.state(ctx, id)
	if e != nil {
		return nil, e
	}
	defer release(s)
	ctx, cancel := bounded(ctx, cfg)
	defer cancel()
	tools, e := m.tools(ctx, s, cfg)
	if e != nil {
		return nil, e
	}
	// What was switched off during the listing is not in it.
	m.configMu.Lock()
	defer m.configMu.Unlock()
	if cfg, e = m.current(s, id); e != nil {
		return nil, e
	}
	return slices.DeleteFunc(tools, func(t Tool) bool { return !allowed(cfg, t.Name) }), nil
}
func (m *Manager) DescribeTool(ctx context.Context, id, name string) (Tool, error) {
	ts, e := m.ListTools(ctx, id)
	if e != nil {
		return Tool{}, e
	}
	for _, t := range ts {
		if t.Name == name {
			return t, nil
		}
	}
	return Tool{}, failure("KeyError", "unknown or unavailable tool")
}
func (m *Manager) CallTool(ctx context.Context, id, name string, args map[string]any) (any, error) {
	s, cfg, e := m.state(ctx, id)
	if e != nil {
		return nil, e
	}
	defer release(s)
	if e = m.permit(s, id, name); e != nil {
		return nil, e
	}
	ctx, cancel := bounded(ctx, cfg)
	defer cancel()
	ts, e := m.tools(ctx, s, cfg)
	if e != nil {
		return nil, e
	}
	found := false
	for _, t := range ts {
		if t.Name == name {
			found = true
			break
		}
	}
	if !found {
		return nil, failure("KeyError", "unknown tool")
	}
	// From here the call runs, and a switch no longer stops it.
	if e = m.permit(s, id, name); e != nil {
		return nil, e
	}
	res, e := s.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if e != nil {
		if ctx.Err() != nil {
			if cfg.Transport == "stdio" {
				s.stopStdio()
				m.invalidate(s)
			}
			return nil, failure("McpCancelled", "tool call cancelled or timed out; outcome unknown, do not retry writes")
		}
		// A JSON-RPC error answer is the server refusing this call; the session itself is alive.
		var rpc *jsonrpc.Error
		if errors.As(e, &rpc) && !(cfg.Transport == "http" && rpc.Code == transportRejected && rpc.Message == "rejected by transport") {
			s.markVerified()
			return nil, failure("McpToolError", "server rejected the tool call; outcome unknown, do not retry writes")
		}
		s.setError(failure("McpConnectionError", "connection lost during tool call; check owner connection setup"))
		m.invalidate(s)
		return nil, failure("McpToolError", "tool call failed; outcome unknown, do not retry writes")
	}
	s.markVerified()
	if res.NeedsInput() {
		return nil, failure("McpOwnerInteractionRequired", "server requires owner interaction; no automatic retry was performed")
	}
	if res.IsError {
		return nil, toolFailure(res, s.credentials())
	}
	return decodeCallResult(res, s.credentials())
}
func (m *Manager) invalidate(s *connection) {
	s.stopStdio()
	s.metaMu.Lock()
	s.metadata.VerifiedAt = ""
	s.metaMu.Unlock()
	if s.session != nil {
		_ = s.session.Close()
	}
	s.session = nil
}
func sortedIDs(c Config) []string {
	ids := make([]string, 0, len(c.MCPServers))
	for id := range c.MCPServers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
