package mcp

import (
	"context"
	"time"

	"golang.org/x/oauth2"
)

// DevicePrompt deliberately excludes device_code, access tokens and refresh tokens.
// It is owner CLI data, never a model tool response.
type DevicePrompt struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               int64
}

// LoginDevice implements owner-initiated RFC8628. Endpoints and client ID must
// be explicitly configured by the owner; agent requests never invoke this flow.
func (m *Manager) LoginDevice(ctx context.Context, id string, present func(DevicePrompt) error) error {
	c, e := m.readConfig()
	if e != nil {
		return e
	}
	cfg, ok := c.MCPServers[id]
	if !ok {
		return failure("KeyError", "unknown connection")
	}
	oc := cfg.OAuth
	if cfg.Disabled || cfg.Transport != "http" || cfg.CredentialRef == "" || present == nil || oc == nil || oc.ClientID == "" || !safeURL(oc.DeviceAuthorizationEndpoint) || !safeURL(oc.TokenEndpoint) {
		return failure("McpConfigError", "device login requires owner HTTP connection, credentialRef, clientId, deviceAuthorizationEndpoint and tokenEndpoint")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	hc := tokenHTTPClient()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, hc)
	authcfg := &oauth2.Config{ClientID: oc.ClientID, Scopes: append([]string{}, oc.Scopes...), Endpoint: oauth2.Endpoint{DeviceAuthURL: oc.DeviceAuthorizationEndpoint, TokenURL: oc.TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams}}
	resource := oauth2.SetAuthURLParam("resource", cfg.URL)
	device, e := authcfg.DeviceAuth(ctx, resource)
	if e != nil {
		return failure("McpLoginError", "device authorization request failed; check owner provider setup")
	}
	if device.DeviceCode == "" || device.UserCode == "" || !safeURL(device.VerificationURI) || (device.VerificationURIComplete != "" && !safeURL(device.VerificationURIComplete)) || device.Interval < 0 || device.Interval > 300 || device.Expiry.IsZero() || !device.Expiry.After(time.Now()) {
		return failure("McpLoginError", "provider returned invalid device authorization details")
	}
	prompt := DevicePrompt{UserCode: device.UserCode, VerificationURI: device.VerificationURI, VerificationURIComplete: device.VerificationURIComplete, ExpiresIn: int64(time.Until(device.Expiry).Seconds())}
	if e = present(prompt); e != nil {
		return failure("McpLoginError", "cannot present device authorization instructions")
	}
	token, e := authcfg.DeviceAccessToken(ctx, device, resource)
	if e != nil {
		return failure("McpLoginError", "device login denied, expired or cancelled; no tool call was performed")
	}
	if token == nil || token.AccessToken == "" {
		return failure("McpLoginError", "device login returned no token")
	}
	if e = m.SaveCredential(cfg.CredentialRef, Credential{Token: token, OAuth: authcfg}); e != nil {
		return e
	}
	// Token storage alone is never reported as connected: verify a real handshake.
	s, server, e := m.state(ctx, id)
	if e != nil {
		return e
	}
	defer release(s)
	boundedCtx, stop := bounded(ctx, server)
	defer stop()
	return m.connect(boundedCtx, s, server)
}
