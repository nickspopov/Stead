package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestRefreshTokenRedirectNeverForwardsCredentials(t *testing.T) {
	for _, status := range []int{307, 308} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var receiverCalls, tokenCalls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receiverCalls.Add(1)
				b, _ := io.ReadAll(r.Body)
				t.Errorf("redirect receiver contacted; body=%q", b)
			}))
			defer receiver.Close()
			token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tokenCalls.Add(1)
				_ = r.ParseForm()
				if r.Form.Get("refresh_token") != "synthetic-refresh-secret" {
					t.Error("original token endpoint did not receive expected refresh")
				}
				http.Redirect(w, r, receiver.URL, status)
			}))
			defer token.Close()
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"fixture": {Transport: "http", URL: token.URL + "/mcp", CredentialRef: "fixture"}})
			cred := Credential{Token: &oauth2.Token{AccessToken: "expired-synthetic-access", RefreshToken: "synthetic-refresh-secret", Expiry: time.Now().Add(-time.Hour)}, OAuth: &oauth2.Config{ClientID: "fixture-client", Endpoint: oauth2.Endpoint{TokenURL: token.URL, AuthStyle: oauth2.AuthStyleInParams}}}
			if e := m.SaveCredential("fixture", cred); e != nil {
				t.Fatal(e)
			}
			before, _ := os.ReadFile(m.credentialPath("fixture"))
			_, e := m.ListTools(context.Background(), "fixture")
			if e == nil {
				t.Fatal("redirected refresh accepted")
			}
			if strings.Contains(e.Error(), "synthetic-refresh-secret") {
				t.Fatal("token leaked into error")
			}
			after, _ := os.ReadFile(m.credentialPath("fixture"))
			if !bytes.Equal(before, after) {
				t.Fatal("failed refresh changed stored credentials")
			}
			if receiverCalls.Load() != 0 || tokenCalls.Load() == 0 {
				t.Fatalf("receiver=%d token=%d", receiverCalls.Load(), tokenCalls.Load())
			}
		})
	}
}
func TestAuthorizationCodeRedirectNeverForwardsCodeOrVerifier(t *testing.T) {
	for _, status := range []int{307, 308} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var receiverCalls, tokenCalls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receiverCalls.Add(1)
				b, _ := io.ReadAll(r.Body)
				t.Errorf("authorization redirect receiver contacted; body=%q", b)
			}))
			defer receiver.Close()
			var server *httptest.Server
			mux := http.NewServeMux()
			writeJSON := func(w http.ResponseWriter, v any) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			}
			mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, map[string]any{"resource": server.URL + "/mcp", "authorization_servers": []string{server.URL}})
			})
			mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, map[string]any{"issuer": server.URL, "authorization_endpoint": server.URL + "/authorize", "token_endpoint": server.URL + "/token", "response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"}})
			})
			mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+server.URL+`/.well-known/oauth-protected-resource/mcp"`)
				w.WriteHeader(401)
			})
			mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
				tokenCalls.Add(1)
				_ = r.ParseForm()
				if r.Form.Get("code") != "synthetic-auth-code" || r.Form.Get("code_verifier") == "" {
					t.Error("exchange did not send original code+PKCE")
				}
				http.Redirect(w, r, receiver.URL, status)
			})
			server = httptest.NewServer(mux)
			defer server.Close()
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"fixture": {Transport: "http", URL: server.URL + "/mcp", CredentialRef: "fixture", OAuth: &OAuthConfig{ClientID: "fixture-client"}}})
			if e := m.SaveCredential("fixture", Credential{Headers: map[string]string{"X-Existing": "unchanged"}}); e != nil {
				t.Fatal(e)
			}
			before, _ := os.ReadFile(m.credentialPath("fixture"))
			e := m.Login(context.Background(), "fixture", func(raw string) error {
				authURL, _ := url.Parse(raw)
				q := authURL.Query()
				callback, _ := url.Parse(q.Get("redirect_uri"))
				values := callback.Query()
				values.Set("code", "synthetic-auth-code")
				values.Set("state", q.Get("state"))
				callback.RawQuery = values.Encode()
				resp, e := http.Get(callback.String())
				if e != nil {
					return e
				}
				resp.Body.Close()
				return nil
			})
			if e == nil {
				t.Fatal("redirected exchange accepted")
			}
			if strings.Contains(e.Error(), "synthetic-auth-code") {
				t.Fatal("authorization code leaked in error")
			}
			after, _ := os.ReadFile(m.credentialPath("fixture"))
			if !bytes.Equal(before, after) {
				t.Fatal("failed exchange changed credentials")
			}
			if receiverCalls.Load() != 0 || tokenCalls.Load() == 0 {
				t.Fatalf("receiver=%d token=%d", receiverCalls.Load(), tokenCalls.Load())
			}
		})
	}
}
func TestOAuthDiscoveryGETRedirectStillSupported(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("public discovery metadata")) }))
	defer final.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, final.URL, 307) }))
	defer source.Close()
	resp, e := loginHTTPClient().Get(source.URL)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "public discovery metadata" {
		t.Fatal("GET-only discovery redirect broken")
	}
}
