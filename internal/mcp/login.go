package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// Login is owner-only. open presents the authorization URL to the owner, never
// to the model. A model request must never call Login, including on HTTP 401.
func (m *Manager) Login(ctx context.Context, id string, open func(string) error) error {
	c, e := m.readConfig()
	if e != nil {
		return e
	}
	cfg, ok := c.MCPServers[id]
	if !ok {
		return failure("KeyError", "unknown connection")
	}
	if cfg.Disabled || cfg.Transport != "http" || cfg.CredentialRef == "" || open == nil {
		return failure("McpConfigError", "owner OAuth login requires enabled HTTP connection, credentialRef, and URL presenter")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	oc := cfg.OAuth
	if oc == nil {
		oc = &OAuthConfig{}
	}
	redirect := oc.RedirectURL
	if redirect == "" {
		redirect = "http://127.0.0.1:0/callback"
	}
	ru, e := url.Parse(redirect)
	if e != nil || ru.Scheme != "http" || ru.User != nil || ru.RawQuery != "" || ru.Fragment != "" || (ru.Hostname() != "127.0.0.1" && ru.Hostname() != "::1") || ru.Port() == "" {
		return failure("McpConfigError", "OAuth redirect must be an explicit loopback IP HTTP URL with port")
	}
	listener, e := net.Listen("tcp", ru.Host)
	if e != nil {
		return failure("McpLoginError", "cannot bind OAuth loopback callback")
	}
	defer listener.Close()
	ru.Host = listener.Addr().String()
	if ru.Path == "" {
		ru.Path = "/callback"
	}
	redirect = ru.String()
	fetch := func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		au, e := url.Parse(args.URL)
		if e != nil || !safeURL(args.URL) {
			return nil, errors.New("invalid authorization URL")
		}
		state := au.Query().Get("state")
		if state == "" {
			return nil, errors.New("missing OAuth state")
		}
		results := make(chan *auth.AuthorizationResult, 1)
		mux := http.NewServeMux()
		mux.HandleFunc(ru.Path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			q := r.URL.Query()
			if r.Method != "GET" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 || q.Get("code") == "" || q.Get("error") != "" {
				http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
				return
			}
			select {
			case results <- &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}:
				io.WriteString(w, "MCP login received. You may close this window.")
			default:
				http.Error(w, "Callback already received", http.StatusConflict)
			}
		})
		server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		defer server.Close()
		go func() { _ = server.Serve(listener) }()
		if e = open(args.URL); e != nil {
			return nil, errors.New("cannot present OAuth authorization URL")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-results:
			return r, nil
		}
	}
	credential := Credential{}
	hc := loginHTTPClient()
	ac := &auth.AuthorizationCodeHandlerConfig{RedirectURL: redirect, AuthorizationCodeFetcher: fetch, RequestRefreshToken: true, Client: hc, ScopeFilter: func([]string) []string { return append([]string{}, oc.Scopes...) }, NewTokenSource: func(_ context.Context, c *oauth2.Config, t *oauth2.Token) (oauth2.TokenSource, error) {
		credential = Credential{OAuth: c, Token: t}
		if e := m.SaveCredential(cfg.CredentialRef, credential); e != nil {
			return nil, e
		}
		return oauth2.StaticTokenSource(t), nil
	}}
	if oc.ClientID != "" {
		ac.PreregisteredClient = &oauthex.ClientCredentials{ClientID: oc.ClientID}
	} else if oc.ClientIDMetadataURL != "" {
		ac.ClientIDMetadataDocumentConfig = &auth.ClientIDMetadataDocumentConfig{URL: oc.ClientIDMetadataURL}
	} else {
		ac.DynamicClientRegistrationConfig = &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{RedirectURIs: []string{redirect}, ClientName: "stead", GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none"}}
	}
	handler, e := auth.NewAuthorizationCodeHandler(ac)
	if e != nil {
		return failure("McpLoginError", "invalid owner OAuth registration configuration")
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "stead", Version: "2"}, clientOptions())
	session, e := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: hc, OAuthHandler: handler, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if e != nil {
		return failure("McpLoginError", "OAuth login or MCP verification failed; check provider registration, redirect URL and owner consent")
	}
	defer session.Close()
	// Providers that require no OAuth challenge need no credential. No token is invented.
	if credential.Token == nil {
		return failure("McpLoginError", "server did not complete an OAuth authorization challenge")
	}
	return nil
}
