package webgateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

const cookieName = "stead_web_8787"

func newGateway(t *testing.T, origin string) (string, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	api := http.NewServeMux()
	api.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			http.Error(w, "credentials leaked to the local API", http.StatusTeapot)
			return
		}
		io.WriteString(w, `{"protocol_version":2}`)
	})
	api.HandleFunc("POST /v1/profiles/default/commands", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	api.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, ": connected\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	static := fstest.MapFS{"web.html": {Data: []byte("<!DOCTYPE html><title>Stead web</title>")}, "assets/app.js": {Data: []byte("console.log(1)")}, "mermaid.html": {Data: []byte("<html>")}, "board.html": {Data: []byte("<html>board")}}
	server := httptest.NewServer(New(Config{Home: home, API: api, Static: static, CookieName: cookieName, Origin: origin, Recheck: 20 * time.Millisecond}))
	t.Cleanup(server.Close)
	return home, server
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func do(t *testing.T, method, target string, header map[string]string, body io.Reader) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		request.Header.Set(k, v)
	}
	response, err := noRedirect.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func login(t *testing.T, server *httptest.Server, token, origin string) *http.Response {
	t.Helper()
	return do(t, "POST", server.URL+"/login", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": origin}, strings.NewReader(url.Values{"token": {token}}.Encode()))
}

func TestBearerAuth(t *testing.T) {
	home, server := newGateway(t, "")
	token, err := CreateToken(home, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if r := do(t, "GET", server.URL+"/v1/info", nil, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", r.StatusCode)
	} else if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), `"code":"unauthorized"`) {
		t.Fatalf("no token body: %s", body)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Authorization": "Bearer steadw_wrong"}, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", r.StatusCode)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Authorization": "Bearer " + token}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("good token: %d", r.StatusCode)
	}
	if err := RevokeToken(home, "phone"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Authorization": "Bearer " + token}, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", r.StatusCode)
	}
}

func TestEventsStreamAuthAndRevocation(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "phone")
	if r := do(t, "GET", server.URL+"/v1/events", nil, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("events without token: %d", r.StatusCode)
	}
	r := do(t, "GET", server.URL+"/v1/events", map[string]string{"Authorization": "Bearer " + token}, nil)
	if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events with token: %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(r.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != ": connected\n" {
		t.Fatalf("first frame %q, %v", line, err)
	}
	if err := RevokeToken(home, "phone"); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { _, err := io.ReadAll(reader); ended <- err }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the open stream outlived its revoked token")
	}
}

func TestBrowserLoginSessionAndCSRF(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "laptop")
	if r := do(t, "GET", server.URL+"/", nil, nil); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/login" {
		t.Fatalf("page without credential: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	for _, path := range []string{"/login", "/assets/app.js", "/mermaid.html", "/board.html"} {
		if r := do(t, "GET", server.URL+path, nil, nil); r.StatusCode != http.StatusOK {
			t.Fatalf("public %s: %d", path, r.StatusCode)
		}
	}
	// A failed sign-in redirects (POST-redirect-GET): Back or reload never resubmits the form.
	if r := login(t, server, "steadw_wrong", server.URL); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/login?error=invalid" {
		t.Fatalf("bad login: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r := do(t, "GET", server.URL+"/login?error=invalid", nil, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("login page after a bad token: %d", r.StatusCode)
	} else if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), "That token is not valid.") {
		t.Fatalf("login page after a bad token: %s", body)
	}
	if r := do(t, "GET", server.URL+"/favicon.ico", nil, nil); r.StatusCode != http.StatusNoContent {
		t.Fatalf("favicon: %d", r.StatusCode)
	}
	if r := login(t, server, token, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("login without Origin: %d", r.StatusCode)
	}
	r := login(t, server, token, server.URL)
	cookies := r.Cookies()
	if r.StatusCode != http.StatusSeeOther || len(cookies) != 1 || cookies[0].Name != cookieName || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Secure {
		t.Fatalf("login: %d %+v", r.StatusCode, cookies)
	}
	session := cookies[0].Value
	if !strings.HasPrefix(session, sessionPrefix) || session == token {
		t.Fatalf("cookie holds %q, want a session id", session)
	}
	if data, _ := os.ReadFile(filepath.Join(home, TokensFile)); strings.Contains(string(data), session) {
		t.Fatal("the session id is stored in clear")
	}
	cookie := map[string]string{"Cookie": cookieName + "=" + session}
	if r := do(t, "GET", server.URL+"/login", cookie, nil); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
		t.Fatalf("login page while signed in: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r := do(t, "GET", server.URL+"/", cookie, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("page with cookie: %d", r.StatusCode)
	} else if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), "Stead web") {
		t.Fatalf("page body: %s", body)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Cookie": cookieName + "=" + token}, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("raw token as a cookie: %d", r.StatusCode)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Cookie": "stead_web_9999=" + session}, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie of another port: %d", r.StatusCode)
	}
	post := func(header map[string]string) int {
		header["Cookie"] = cookieName + "=" + session
		return do(t, "POST", server.URL+"/v1/profiles/default/commands", header, strings.NewReader("{}")).StatusCode
	}
	host := strings.TrimPrefix(server.URL, "http://")
	for _, c := range []struct {
		header map[string]string
		want   int
	}{
		{map[string]string{"Origin": server.URL, "Sec-Fetch-Site": "same-origin"}, http.StatusAccepted},
		{map[string]string{"Origin": "https://" + host}, http.StatusAccepted}, // TLS proxy in front
		{map[string]string{}, http.StatusForbidden},                           // unsafe without Origin
		{map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{map[string]string{"Origin": "http://127.0.0.1:1"}, http.StatusForbidden},
		{map[string]string{"Origin": server.URL, "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
	} {
		if code := post(c.header); code != c.want {
			t.Fatalf("%v: %d, want %d", c.header, code, c.want)
		}
	}
	if r := do(t, "POST", server.URL+"/logout", map[string]string{"Cookie": cookieName + "=" + session, "Origin": server.URL}, nil); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d", r.StatusCode)
	}
	if r := do(t, "GET", server.URL+"/v1/info", cookie, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session after logout: %d", r.StatusCode)
	}
	second := login(t, server, token, server.URL).Cookies()[0].Value
	if err := RevokeToken(home, "laptop"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Cookie": cookieName + "=" + second}, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session of a revoked token: %d", r.StatusCode)
	}
}

func TestConfiguredOrigin(t *testing.T) {
	home, server := newGateway(t, "https://mac.tailnet.ts.net")
	token, _ := CreateToken(home, "phone")
	if r := login(t, server, token, server.URL); r.StatusCode != http.StatusForbidden {
		t.Fatalf("login from the listener origin: %d", r.StatusCode)
	}
	r := login(t, server, token, "https://mac.tailnet.ts.net")
	if r.StatusCode != http.StatusSeeOther || !r.Cookies()[0].Secure || r.Cookies()[0].Name != "__Host-"+cookieName {
		t.Fatalf("login from the configured origin: %d %+v", r.StatusCode, r.Cookies())
	}
}

func TestTokenStore(t *testing.T) {
	home := t.TempDir()
	token, err := CreateToken(home, "phone")
	if err != nil || !strings.HasPrefix(token, tokenPrefix) {
		t.Fatalf("create: %q %v", token, err)
	}
	if _, err := CreateToken(home, "phone"); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err := CreateToken(home, "../x"); err == nil {
		t.Fatal("invalid name accepted")
	}
	data, err := os.ReadFile(filepath.Join(home, TokensFile))
	if err != nil || strings.Contains(string(data), token) {
		t.Fatalf("token file holds the secret or is missing: %v", err)
	}
	if info, _ := os.Stat(filepath.Join(home, TokensFile)); info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v", info.Mode().Perm())
	}
	if device, _ := find(home, token, false); device != "phone" {
		t.Fatal("created token does not verify")
	}
	if device, _ := find(home, token, true); device != "" {
		t.Fatal("a token is accepted as a session")
	}
	if err := RevokeToken(home, "tablet"); err == nil {
		t.Fatal("revoking an unknown name succeeded")
	}
}

// Concurrent writers never lose an update: every create lands and a revoke
// that succeeded is never written back.
func TestTokenUpdatesAreSerialized(t *testing.T) {
	home := t.TempDir()
	for i := range 10 {
		if _, err := CreateToken(home, "old"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(2)
		go func() { defer wg.Done(); CreateToken(home, "new"+string(rune('a'+i))) }()
		go func() { defer wg.Done(); RevokeToken(home, "old"+string(rune('a'+i))) }()
	}
	wg.Wait()
	tokens, err := ListTokens(home)
	if err != nil || len(tokens) != 10 {
		t.Fatalf("after concurrent updates: %d tokens, %v", len(tokens), err)
	}
	for _, tok := range tokens {
		if !strings.HasPrefix(tok.Name, "new") {
			t.Fatalf("revoked %s came back", tok.Name)
		}
	}
}

func TestPublicStaticRoutes(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "laptop")
	session := login(t, server, token, server.URL).Cookies()[0].Value
	r := do(t, "GET", server.URL+"/assets/app.js", nil, nil)
	if r.StatusCode != http.StatusOK || r.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("public asset: %d %q", r.StatusCode, r.Header.Get("Access-Control-Allow-Origin"))
	}
	r = do(t, "GET", server.URL+"/mermaid.html", nil, nil)
	if r.StatusCode != http.StatusOK || r.Header.Get("Content-Security-Policy") != "sandbox allow-scripts" || r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("mermaid page: %d %v", r.StatusCode, r.Header)
	}
	if want := "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; media-src blob:; form-action 'none'; base-uri 'none'"; BoardCSP != want {
		t.Fatalf("a board may load %s", BoardCSP)
	}
	r = do(t, "GET", server.URL+"/board.html", nil, nil)
	if body, _ := io.ReadAll(r.Body); r.StatusCode != http.StatusOK || r.Header.Get("Content-Security-Policy") != BoardCSP || !strings.HasPrefix(BoardCSP, "sandbox allow-scripts;") || string(body) != "<html>board" {
		t.Fatalf("board page: %d %v %q", r.StatusCode, r.Header, body)
	}
	for _, path := range []string{"/assets/", "/assets/%2e%2e/web.html", "/assets/..%2fweb.html", "/assets/%2e%2e%2fmermaid.html"} {
		if r := do(t, "GET", server.URL+path, nil, nil); r.StatusCode != http.StatusNotFound {
			t.Fatalf("%s without credential: %d", path, r.StatusCode)
		}
	}
	if r := do(t, "GET", server.URL+"/web.html", nil, nil); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("/web.html without credential: %d", r.StatusCode)
	}
	if r := do(t, "GET", server.URL+"/web.html", map[string]string{"Cookie": cookieName + "=" + session}, nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("/web.html with credential: %d (only / serves the page)", r.StatusCode)
	}
	if r := do(t, "GET", server.URL+"/v1/info", map[string]string{"Cookie": cookieName + "=" + session}, nil); r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS header on an authenticated route")
	}
}

// A non-Bearer Authorization header never falls back to the cookie, so it
// cannot switch the cookie's same-origin check off.
func TestForeignAuthorizationDoesNotUseTheCookie(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "laptop")
	session := login(t, server, token, server.URL).Cookies()[0].Value
	for _, origin := range []string{"http://evil.example", ""} {
		header := map[string]string{"Cookie": cookieName + "=" + session, "Authorization": "Basic eDp5"}
		if origin != "" {
			header["Origin"] = origin
		}
		if r := do(t, "POST", server.URL+"/v1/profiles/default/commands", header, strings.NewReader("{}")); r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("cookie + Basic, Origin %q: %d", origin, r.StatusCode)
		}
	}
}

func TestUnauthenticatedSignInDoesNotWrite(t *testing.T) {
	home, server := newGateway(t, "")
	CreateToken(home, "laptop")
	before, _ := os.ReadFile(filepath.Join(home, TokensFile))
	stat, _ := os.Stat(filepath.Join(home, TokensFile))
	time.Sleep(20 * time.Millisecond)
	login(t, server, "steadw_wrong", server.URL)
	do(t, "POST", server.URL+"/logout", map[string]string{"Cookie": cookieName + "=steads_junk", "Origin": server.URL}, nil)
	after, _ := os.ReadFile(filepath.Join(home, TokensFile))
	stat2, _ := os.Stat(filepath.Join(home, TokensFile))
	if string(before) != string(after) || !stat.ModTime().Equal(stat2.ModTime()) {
		t.Fatal("a wrong sign-in or a junk sign-out rewrote the token file")
	}
}

func TestStreamEndsOnUnreadableTokenFile(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "phone")
	r := do(t, "GET", server.URL+"/v1/events", map[string]string{"Authorization": "Bearer " + token}, nil)
	reader := bufio.NewReader(r.Body)
	reader.ReadString('\n')
	if err := os.WriteFile(filepath.Join(home, TokensFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { io.ReadAll(reader); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived an unreadable token file")
	}
}

func TestSessionExpirySlides(t *testing.T) {
	home, server := newGateway(t, "")
	token, _ := CreateToken(home, "laptop")
	session := login(t, server, token, server.URL).Cookies()[0].Value
	age := func(d time.Duration) {
		tokens, _ := ListTokens(home)
		tokens[0].Sessions[0].Used = time.Now().Add(-d)
		data, _ := json.Marshal(tokens)
		os.WriteFile(filepath.Join(home, TokensFile), data, 0o600)
	}
	cookie := map[string]string{"Cookie": cookieName + "=" + session}
	age(2 * 24 * time.Hour)
	if r := do(t, "GET", server.URL+"/v1/info", cookie, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("session used 2 days ago: %d", r.StatusCode)
	}
	if tokens, _ := ListTokens(home); time.Since(tokens[0].Sessions[0].Used) > time.Minute {
		t.Fatal("use did not move the expiry forward")
	}
	age(31 * 24 * time.Hour)
	if r := do(t, "GET", server.URL+"/v1/info", cookie, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session unused for 31 days: %d", r.StatusCode)
	}
}

func TestLoginNextRedirectForBoardWindow(t *testing.T) {
	home, server := newGateway(t, "")
	token, err := CreateToken(home, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	target := "/?board=global%3Aops&profile=default"
	r := do(t, "GET", server.URL+target, nil, nil)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/login?next="+url.QueryEscape(target) {
		t.Fatalf("unauthenticated board window: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	form := url.Values{"token": {token}, "next": {target}}.Encode()
	r = do(t, "POST", server.URL+"/login", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": server.URL}, strings.NewReader(form))
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != target {
		t.Fatalf("post login redirect: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	// Open redirect attempts and non-page destinations fall back to "/".
	for _, bad := range []string{"//evil.example/x", "https://evil.example/", "/\\evil", "/login", "/logout", "/v1/info", "/%2f", "/?board=global#frag"} {
		form := url.Values{"token": {token}, "next": {bad}}.Encode()
		r := do(t, "POST", server.URL+"/login", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": server.URL}, strings.NewReader(form))
		if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
			t.Fatalf("bad next %q: %d %q", bad, r.StatusCode, r.Header.Get("Location"))
		}
	}
}
