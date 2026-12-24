// Package mcp owns explicitly configured MCP connections. It never connects new services
// or reads ambient credentials on behalf of the model.
package mcp

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/oauth2"
)

type Error struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *Error) Error() string           { return e.Kind + ": " + e.Message }
func failure(kind, message string) error { return &Error{kind, message} }

// Config contains owner-written connection data, never inline credentials.
type Config struct {
	MCPServers map[string]ServerConfig `json:"mcpServers"`
	Catalog    *CatalogConfig          `json:"catalog,omitempty"`
}

// CatalogConfig explicitly opts into public, unauthenticated registry metadata.
type CatalogConfig struct {
	URL string `json:"url"`
}
type ServerConfig struct {
	Name          string            `json:"name,omitempty"`
	Description   string            `json:"description,omitempty"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	URL           string            `json:"url,omitempty"`
	Env           map[string]string `json:"env,omitempty"` // explicit nonsecret values; no inherited environment
	CredentialRef string            `json:"credentialRef,omitempty"`
	Disabled      bool              `json:"disabled,omitempty"`
	EnabledTools  []string          `json:"enabledTools"`
	DisabledTools []string          `json:"disabledTools,omitempty"`
	CallTimeoutMs int               `json:"callTimeoutMs,omitempty"`
	OAuth         *OAuthConfig      `json:"oauth,omitempty"`
}
type OAuthConfig struct {
	ClientID                    string   `json:"clientId,omitempty"`
	ClientIDMetadataURL         string   `json:"clientIdMetadataUrl,omitempty"`
	RedirectURL                 string   `json:"redirectUrl,omitempty"`
	Scopes                      []string `json:"scopes,omitempty"`
	DeviceAuthorizationEndpoint string   `json:"deviceAuthorizationEndpoint,omitempty"`
	TokenEndpoint               string   `json:"tokenEndpoint,omitempty"`
}

// Credential is owner-only data. Never return it through model-facing APIs.
type Credential struct {
	Headers map[string]string `json:"headers,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Token   *oauth2.Token     `json:"token,omitempty"`
	OAuth   *oauth2.Config    `json:"oauth,omitempty"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// fingerprint covers what a connection is made with. What the owner switches or
// names is not part of it, so a switch leaves the server and its calls alone.
func (c ServerConfig) fingerprint() [32]byte {
	c.Name, c.Description, c.Disabled, c.EnabledTools, c.DisabledTools = "", "", false, nil, nil
	b, _ := json.Marshal(c)
	return sha256.Sum256(b)
}

func (m *Manager) configPath() string { return filepath.Join(m.home, "mcp.json") }

func (m *Manager) readConfig() (Config, error) {
	m.configMu.Lock()
	defer m.configMu.Unlock()
	return m.load()
}

// load reads and applies mcp.json. It needs configMu.
func (m *Manager) load() (Config, error) {
	b, err := os.ReadFile(m.configPath())
	if errors.Is(err, os.ErrNotExist) {
		b, err = []byte(`{"mcpServers":{}}`), nil
	}
	if err != nil {
		return Config{}, failure("McpConfigError", "cannot read MCP configuration")
	}
	return m.adopt(b)
}

// adopt checks the content of mcp.json and applies it. It needs configMu.
func (m *Manager) adopt(b []byte) (Config, error) {
	var c Config
	if json.Unmarshal(b, &c) != nil {
		return c, failure("McpConfigError", "cannot read MCP configuration")
	}
	if c.Catalog != nil && !safeURL(c.Catalog.URL) {
		return c, failure("McpConfigError", "catalog URL requires HTTPS or loopback HTTP without userinfo or fragment")
	}
	for id, s := range c.MCPServers {
		if !identifier.MatchString(id) || (s.CredentialRef != "" && !identifier.MatchString(s.CredentialRef)) {
			return c, failure("McpConfigError", "invalid connection or credential identifier")
		}
		if s.Transport != "stdio" && s.Transport != "http" {
			return c, failure("McpConfigError", "transport must be stdio or http")
		}
		if s.Transport == "stdio" && !filepath.IsAbs(s.Command) {
			return c, failure("McpConfigError", "stdio command must be an absolute path")
		}
		if s.Transport == "http" && !safeURL(s.URL) {
			return c, failure("McpConfigError", "HTTP endpoint requires HTTPS or loopback HTTP without userinfo or fragment")
		}
		if s.CallTimeoutMs < 0 {
			return c, failure("McpConfigError", "callTimeoutMs must not be negative")
		}
	}
	m.reconcile(c)
	return c, nil
}
func safeURL(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Fragment != "" || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}
func (m *Manager) credentialPath(ref string) string {
	return filepath.Join(m.home, "auth", "mcp", ref+".json")
}
func (m *Manager) readCredential(ref string) (Credential, error) {
	var c Credential
	if ref == "" {
		return c, nil
	}
	p := m.credentialPath(ref)
	info, e := os.Lstat(p)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return c, failure("McpCredentialsUnavailable", "credential missing or permissions are not owner-only; use owner MCP login/setup")
	}
	b, e := os.ReadFile(p)
	if e != nil || json.Unmarshal(b, &c) != nil {
		return c, failure("McpCredentialsUnavailable", "cannot read credential; use owner MCP login/setup")
	}
	return c, nil
}

// SaveCredential is an owner CLI API. Do not expose it as a model tool.
func (m *Manager) SaveCredential(ref string, c Credential) error {
	if !identifier.MatchString(ref) {
		return failure("McpConfigError", "invalid credential reference")
	}
	dir := filepath.Dir(m.credentialPath(ref))
	if e := os.MkdirAll(dir, 0700); e != nil {
		return failure("McpCredentialsUnavailable", "cannot create credential directory")
	}
	if e := os.Chmod(dir, 0700); e != nil {
		return failure("McpCredentialsUnavailable", "cannot protect credential directory")
	}
	b, e := json.Marshal(c)
	if e != nil {
		return failure("McpCredentialsUnavailable", "cannot encode credential")
	}
	f, e := os.CreateTemp(dir, ".credential-*")
	if e != nil {
		return failure("McpCredentialsUnavailable", "cannot save credential")
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e == nil {
		e = os.Rename(f.Name(), m.credentialPath(ref))
	}
	if e != nil {
		return failure("McpCredentialsUnavailable", "cannot save credential")
	}
	return nil
}
func secrets(c Credential) []string {
	var out []string
	for _, v := range c.Headers {
		out = append(out, v)
		if strings.HasPrefix(v, "Bearer ") {
			out = append(out, strings.TrimPrefix(v, "Bearer "))
		}
	}
	for _, v := range c.Env {
		out = append(out, v)
	}
	if c.Token != nil {
		out = append(out, c.Token.AccessToken, c.Token.RefreshToken)
	}
	if c.OAuth != nil {
		out = append(out, c.OAuth.ClientSecret)
	}
	return out
}
func scrub(s string, c Credential) string {
	for _, v := range secrets(c) {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[REDACTED]")
		}
	}
	return s
}
