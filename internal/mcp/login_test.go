package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOwnerOAuthPKCEStateDCRPersistenceAndRefresh(t *testing.T) {
	var ts *httptest.Server
	var challenge, redirect string
	var mu sync.Mutex
	var refreshes, registrations atomic.Int32
	var rejectRefresh atomic.Bool
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return fixtureServer() }, nil)
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resource": ts.URL + "/mcp", "authorization_servers": []string{ts.URL}, "scopes_supported": []string{"read", "write", "offline_access"}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"issuer": ts.URL, "authorization_endpoint": ts.URL + "/authorize", "token_endpoint": ts.URL + "/token", "registration_endpoint": ts.URL + "/register", "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"}, "scopes_supported": []string{"read", "write", "offline_access"}})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		registrations.Add(1)
		var body struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.RedirectURIs) != 1 {
			http.Error(w, "bad registration", 400)
			return
		}
		mu.Lock()
		redirect = body.RedirectURIs[0]
		mu.Unlock()
		writeJSON(w, map[string]any{"client_id": "fixture-client", "redirect_uris": body.RedirectURIs, "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		defer mu.Unlock()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("client_id") != "fixture-client" || q.Get("redirect_uri") != redirect || q.Get("resource") != ts.URL+"/mcp" || strings.Contains(q.Get("scope"), "write") {
			http.Error(w, "bad authorization request", 400)
			return
		}
		challenge = q.Get("code_challenge")
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set("code", "fixture-code")
		v.Set("state", q.Get("state"))
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") == "refresh_token" {
			refreshes.Add(1)
			if rejectRefresh.Load() {
				w.WriteHeader(400)
				writeJSON(w, map[string]any{"error": "invalid_grant", "error_description": "private-server-token-must-not-escape"})
				return
			}
			if r.Form.Get("refresh_token") != "fixture-refresh" {
				http.Error(w, "bad refresh", 400)
				return
			}
			writeJSON(w, map[string]any{"access_token": "fixture-refreshed", "refresh_token": "fixture-rotated", "token_type": "Bearer", "expires_in": 3600})
			return
		}
		mu.Lock()
		expected := challenge
		mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "fixture-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != expected || r.Form.Get("resource") != ts.URL+"/mcp" {
			http.Error(w, "PKCE validation failed", 400)
			return
		}
		writeJSON(w, map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh", "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		a := r.Header.Get("Authorization")
		if a != "Bearer fixture-access" && a != "Bearer fixture-refreshed" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, ts.URL))
			w.WriteHeader(401)
			return
		}
		handler.ServeHTTP(w, r)
	})
	ts = httptest.NewServer(mux)
	defer ts.Close()
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"oauth": {Transport: "http", URL: ts.URL + "/mcp", CredentialRef: "oauth", OAuth: &OAuthConfig{Scopes: []string{"read"}}}})
	var ownerPrompts atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := m.Login(ctx, "oauth", func(raw string) error {
		ownerPrompts.Add(1)
		// A hostile local callback with a wrong state must not terminate the login.
		u, _ := url.Parse(raw)
		callback, _ := url.Parse(u.Query().Get("redirect_uri"))
		bad := callback.Query()
		bad.Set("code", "attacker-code")
		bad.Set("state", "wrong-state")
		callback.RawQuery = bad.Encode()
		resp, e := http.Get(callback.String())
		if e != nil {
			return e
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			return fmt.Errorf("wrong state accepted: %d", resp.StatusCode)
		}
		resp, e = http.Get(raw)
		if e != nil {
			return e
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("OAuth browser returned %d", resp.StatusCode)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if ownerPrompts.Load() != 1 || registrations.Load() != 1 {
		t.Fatalf("prompts=%d registrations=%d", ownerPrompts.Load(), registrations.Load())
	}
	cred, e := m.readCredential("oauth")
	if e != nil || cred.Token == nil || cred.OAuth == nil || cred.Token.RefreshToken != "fixture-refresh" {
		t.Fatalf("credential persistence failed %v", e)
	}
	if _, e = m.ListTools(context.Background(), "oauth"); e != nil {
		t.Fatal(e)
	}
	// Expire the persisted token, proving a new manager can refresh without owner interaction.
	cred.Token.Expiry = time.Now().Add(-time.Hour)
	if e = m.SaveCredential("oauth", cred); e != nil {
		t.Fatal(e)
	}
	m2 := New(home)
	defer m2.Close()
	if _, e = m2.ListTools(context.Background(), "oauth"); e != nil {
		t.Fatal(e)
	}
	cred, e = m2.readCredential("oauth")
	if e != nil || cred.Token.RefreshToken != "fixture-rotated" || refreshes.Load() != 1 {
		t.Fatalf("refresh rotation not persisted: %v refreshes=%d", e, refreshes.Load())
	}
	// Refresh failure must not prompt the model or leak the server's error text.
	cred.Token.Expiry = time.Now().Add(-time.Hour)
	cred.Token.RefreshToken = "fixture-refresh"
	if e = m.SaveCredential("oauth", cred); e != nil {
		t.Fatal(e)
	}
	rejectRefresh.Store(true)
	m3 := New(home)
	defer m3.Close()
	_, e = m3.ListTools(context.Background(), "oauth")
	if e == nil || strings.Contains(e.Error(), "private-server-token") {
		t.Fatalf("unsafe refresh error %v", e)
	}
	if ownerPrompts.Load() != 1 {
		t.Fatal("runtime initiated owner OAuth")
	}
}
