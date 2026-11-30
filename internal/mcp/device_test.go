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

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOwnerDeviceOAuthPendingPersistenceHandshake(t *testing.T) {
	var ts *httptest.Server
	var polls atomic.Int32
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return fixtureServer() }, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "owner-client" || r.Form.Get("scope") != "read" || r.Form.Get("resource") != ts.URL+"/mcp" {
			t.Error("device request missing owner scopes/resource")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "private-device-code", "user_code": "ABCD-EFGH", "verification_uri": ts.URL + "/verify", "verification_uri_complete": ts.URL + "/verify?user_code=ABCD-EFGH", "expires_in": 30, "interval": 1})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("device_code") != "private-device-code" || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" || r.Form.Get("resource") != ts.URL+"/mcp" {
			t.Error("invalid device token request")
		}
		w.Header().Set("Content-Type", "application/json")
		if polls.Add(1) == 1 {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "device-access", "refresh_token": "device-refresh", "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer device-access" {
			w.WriteHeader(401)
			return
		}
		handler.ServeHTTP(w, r)
	})
	ts = httptest.NewServer(mux)
	defer ts.Close()
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"device": {Transport: "http", URL: ts.URL + "/mcp", CredentialRef: "device", OAuth: &OAuthConfig{ClientID: "owner-client", Scopes: []string{"read"}, DeviceAuthorizationEndpoint: ts.URL + "/device", TokenEndpoint: ts.URL + "/token"}}})
	var presented atomic.Int32
	e := m.LoginDevice(context.Background(), "device", func(p DevicePrompt) error {
		presented.Add(1)
		raw, _ := json.Marshal(p)
		if strings.Contains(string(raw), "private-device-code") || p.UserCode != "ABCD-EFGH" || p.VerificationURI != ts.URL+"/verify" || p.ExpiresIn <= 0 {
			t.Error("unsafe device presenter")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if polls.Load() != 2 || presented.Load() != 1 {
		t.Fatalf("polls=%d prompts=%d", polls.Load(), presented.Load())
	}
	cred, e := m.readCredential("device")
	if e != nil || cred.Token == nil || cred.Token.RefreshToken != "device-refresh" {
		t.Fatal("device token not persisted")
	}
	ps, e := m.ListPlugins(context.Background(), "connected", 10, "")
	if e != nil || len(ps.Plugins) != 1 {
		t.Fatalf("no verified handshake after device flow %+v %v", ps, e)
	}
	info, e := os.Stat(filepath.Join(home, "auth", "mcp", "device.json"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("device credential mode")
	}
}
func TestDeviceOAuthCancellationAndRedactedFailure(t *testing.T) {
	for _, mode := range []string{"cancel", "denied", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/token" {
					w.WriteHeader(400)
					w.Write([]byte(`{"error":"access_denied","error_description":"private-device-secret"}`))
					return
				}
				uri := "https://example.org/verify"
				interval := 1
				if mode == "invalid" {
					interval = -1
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "private-device-code", "user_code": "SAFE-CODE", "verification_uri": uri, "expires_in": 60, "interval": interval})
			}))
			defer ts.Close()
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"device": {Transport: "http", URL: ts.URL + "/mcp", CredentialRef: "device", OAuth: &OAuthConfig{ClientID: "client", DeviceAuthorizationEndpoint: ts.URL + "/device", TokenEndpoint: ts.URL + "/token"}}})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := m.LoginDevice(ctx, "device", func(DevicePrompt) error {
				if mode == "cancel" {
					cancel()
				}
				return nil
			})
			kind(t, e, "McpLoginError")
			if strings.Contains(e.Error(), "private-device") {
				t.Fatal("device error leaked")
			}
			if _, e = os.Stat(m.credentialPath("device")); !os.IsNotExist(e) {
				t.Fatal("failed login persisted credential")
			}
		})
	}
}
