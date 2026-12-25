package webgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// CodeUnauthorized is the error code of a request without a valid device token.
const CodeUnauthorized = "unauthorized"

// BoardCSP is the board frame's policy (desktop/frontend/src/board/document.ts
// boardCSP) plus the sandbox the page gives the frame.
const BoardCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; media-src blob:; form-action 'none'; base-uri 'none'"

// DefaultRecheck is how often an open event stream re-verifies its credential.
const DefaultRecheck = 10 * time.Second

// Config wires the gateway. Home holds TokensFile; API serves /v1/ (the local
// API without its Unix peer guard); Static is the built frontend with web.html.
// CookieName is the browser session cookie, distinct per listener because
// cookies ignore ports. Origin, when set, is the one origin browsers use (for
// example https://mac.tailnet.ts.net behind tailscale serve); otherwise an
// Origin must name the request's own host:port.
type Config struct {
	Home       string
	API        http.Handler
	Static     fs.FS
	CookieName string
	Origin     string
	Recheck    time.Duration
}

// New serves /login and /logout and the built assets (public code, needed by
// the sandboxed Mermaid and board frames, which carry no cookie) without a credential;
// every other route needs "Authorization: Bearer <device token>" or the
// session cookie set by /login.
func New(config Config) http.Handler {
	if config.Recheck == 0 {
		config.Recheck = DefaultRecheck
	}
	if strings.HasPrefix(config.Origin, "https://") {
		// __Host-: the browser keeps it Secure, Path=/ and bound to this exact host.
		config.CookieName = "__Host-" + config.CookieName
	}
	g := &gateway{Config: config}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", g.loginPage)
	mux.HandleFunc("POST /login", g.login)
	mux.HandleFunc("POST /logout", g.logout)
	// No icon: answer the browser's automatic request without a 404 in the console.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("GET /assets/", assets(config.Static))
	mux.HandleFunc("GET /mermaid.html", func(w http.ResponseWriter, r *http.Request) {
		// Opaque origin even when opened top-level, not only inside the app's sandboxed frame.
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts")
		http.ServeFileFS(w, r, config.Static, "mermaid.html")
	})
	mux.HandleFunc("GET /board.html", func(w http.ResponseWriter, r *http.Request) {
		// The board loader holds no data (boards come from the authenticated
		// /v1 routes through the parent page); it keeps an opaque origin and no network.
		w.Header().Set("Content-Security-Policy", BoardCSP)
		http.ServeFileFS(w, r, config.Static, "board.html")
	})
	mux.Handle("/", g.authenticated(http.HandlerFunc(g.serve)))
	return headers(mux)
}

type gateway struct {
	Config
}

// assets serves only files under dist/assets: no directory listings, nothing
// outside. The files are public build output, so any origin may load them;
// the sandboxed Mermaid frame (origin "null") loads its module with CORS.
func assets(static fs.FS) http.Handler {
	sub, err := fs.Sub(static, "assets")
	if err != nil {
		panic(err) // fs.Sub fails only on an invalid literal name
	}
	files := http.StripPrefix("/assets/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := strings.TrimPrefix(r.URL.Path, "/assets/"); name == "" || strings.HasSuffix(name, "/") {
			http.NotFound(w, r)
			return
		}
		if info, err := fs.Stat(sub, path.Clean(strings.TrimPrefix(r.URL.Path, "/assets/"))); err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		files.ServeHTTP(w, r)
	})
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		// same-origin, not no-referrer: under no-referrer browsers send "Origin: null"
		// on POST, which the same-origin check must refuse.
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin admits a browser request of this gateway's own page. A request
// that changes state must carry an Origin; Sec-Fetch-Site, when sent, must not
// be cross-site or same-site.
func (g *gateway) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	}
	if g.Origin != "" {
		return origin == g.Origin
	}
	// The scheme is not compared: a TLS proxy in front makes it https while
	// this listener sees plain HTTP. The cookie is host-scoped either way.
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

// credential reads the request's device token or session and reports the
// device it belongs to ("" = none) and a function that re-checks it. An
// Authorization header that is not "Bearer <token>" authenticates nothing; it
// never falls back to the cookie.
func (g *gateway) credential(r *http.Request) (string, func() (string, error), error) {
	var check func() (string, error)
	if header := r.Header.Get("Authorization"); header != "" {
		bearer, ok := strings.CutPrefix(header, "Bearer ")
		if !ok {
			return "", nil, nil
		}
		check = func() (string, error) { return find(g.Home, bearer, false) }
	} else if cookie, err := r.Cookie(g.CookieName); err == nil {
		check = func() (string, error) { return find(g.Home, cookie.Value, true) }
	} else {
		return "", nil, nil
	}
	device, err := check()
	return device, check, err
}

func (g *gateway) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		device, check, err := g.credential(r)
		if err != nil {
			fmt.Fprintf(os.Stderr, "web gateway: %v\n", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		if device == "" {
			if strings.HasPrefix(r.URL.Path, "/v1/") || r.Method != http.MethodGet {
				writeError(w, http.StatusUnauthorized, CodeUnauthorized, "a valid device token is required")
			} else {
				http.Redirect(w, r, loginRedirect("", r.URL.RequestURI()), http.StatusSeeOther)
			}
			return
		}
		// The cookie is ambient authority: a cross-site request must not ride on
		// it. Here a non-empty Authorization header is always the Bearer that authenticated.
		if r.Header.Get("Authorization") == "" && !g.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "forbidden", "cross-origin requests are not accepted")
			return
		}
		if r.URL.Path == "/v1/events" {
			r = r.WithContext(g.watch(r.Context(), check))
		}
		next.ServeHTTP(w, r)
	})
}

// watch ends a long-lived request once its credential is revoked.
func (g *gateway) watch(parent context.Context, check func() (string, error)) context.Context {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		defer cancel()
		ticker := time.NewTicker(g.Recheck)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Revoked, expired or an unreadable token file: end the stream.
				if device, err := check(); err != nil || device == "" {
					return
				}
			}
		}
	}()
	return ctx
}

func (g *gateway) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		// The local API refuses browser markers and must never see credentials.
		for _, name := range []string{"Origin", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User", "Cookie", "Authorization"} {
			r.Header.Del(name)
		}
		g.API.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/" {
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFileFS(w, r, g.Static, "web.html")
		return
	}
	http.NotFound(w, r)
}

var loginTemplate = template.Must(template.New("login").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="same-origin">
<title>Stead sign in</title>
<style>
body{font:16px/1.4 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;margin:0;min-height:100vh;display:grid;place-items:center;background:#f6f6f4;color:#1d1d1b}
form{display:flex;flex-direction:column;gap:12px;width:min(360px,calc(100vw - 32px))}
h1{font-size:20px;margin:0}
p{margin:0;color:#6b6b66}
input,button{font:inherit;min-height:44px;padding:10px 12px;border-radius:8px;border:1px solid #d4d4cf}
button{background:#1d1d1b;color:#fff;border-color:#1d1d1b}
.err{color:#b42318}
@media (prefers-color-scheme:dark){body{background:#1b1b1a;color:#ededea}input{background:#262624;color:#ededea;border-color:#3a3a37}button{background:#ededea;color:#1b1b1a}p{color:#a3a39e}}
</style>
</head>
<body>
<form method="post" action="/login">
<h1>Sign in to Stead</h1>
<p>On the computer that runs Stead, run this in a terminal and paste the token it prints:</p>
<p><code>stead web token create my-browser</code></p>
<p>If the command is not found, use <code>~/.local/bin/stead</code>.</p>
{{if .Message}}<p class="err" role="alert">{{.Message}}</p>{{end}}
{{if .Next}}<input type="hidden" name="next" value="{{.Next}}">{{end}}
<input name="token" type="password" autocomplete="current-password" placeholder="steadw_…" required autofocus aria-label="Device token">
<button type="submit">Sign in</button>
</form>
</body>
</html>
`))

// loginMessages are the failures a sign-in redirects back with (?error=), so a
// Back or reload never resubmits the token form.
var loginMessages = map[string]string{
	"invalid":  "That token is not valid.",
	"internal": "The gateway could not update its token list.",
}

type loginView struct {
	Message string
	Next    string
}

// safeNext admits only "/" with a query string (no other path or fragment),
// because "/" is the only HTML page the gateway serves.
func safeNext(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "\\\r\n#") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path != "/" || u.RawPath != "" || u.RawQuery == "" {
		return ""
	}
	return "/?" + u.RawQuery
}

func loginRedirect(errCode, next string) string {
	q := url.Values{}
	if errCode != "" {
		q.Set("error", errCode)
	}
	if clean := safeNext(next); clean != "" {
		q.Set("next", clean)
	}
	if len(q) == 0 {
		return "/login"
	}
	return "/login?" + q.Encode()
}

func (g *gateway) loginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	// A signed-in browser that lands here (Back, a bookmark) goes to the app.
	if device, _, err := g.credential(r); err == nil && device != "" {
		if next == "" {
			next = "/"
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	g.renderLogin(w, loginView{Message: loginMessages[r.URL.Query().Get("error")], Next: next})
}

func (g *gateway) renderLogin(w http.ResponseWriter, view loginView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	loginTemplate.Execute(w, view)
}

func (g *gateway) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: g.CookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: strings.HasPrefix(g.Origin, "https://"), SameSite: http.SameSiteStrictMode}
}

// login trades the device token for a random session id in an HttpOnly,
// SameSite=Strict cookie; the token itself never reaches the browser's jar.
func (g *gateway) login(w http.ResponseWriter, r *http.Request) {
	if !g.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden", "cross-origin requests are not accepted")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	next := safeNext(r.PostFormValue("next"))
	session, err := newSession(g.Home, strings.TrimSpace(r.PostFormValue("token")))
	if err != nil {
		fmt.Fprintf(os.Stderr, "web gateway: %v\n", err)
		http.Redirect(w, r, loginRedirect("internal", next), http.StatusSeeOther)
		return
	}
	if session == "" {
		http.Redirect(w, r, loginRedirect("invalid", next), http.StatusSeeOther)
		return
	}
	http.SetCookie(w, g.cookie(session, int((400*24*time.Hour).Seconds())))
	if next == "" {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (g *gateway) logout(w http.ResponseWriter, r *http.Request) {
	if !g.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden", "cross-origin requests are not accepted")
		return
	}
	if c, err := r.Cookie(g.CookieName); err == nil {
		if err := endSession(g.Home, c.Value); err != nil {
			fmt.Fprintf(os.Stderr, "web gateway: %v\n", err)
			writeError(w, http.StatusInternalServerError, "internal", "the session could not be ended")
			return
		}
	}
	http.SetCookie(w, g.cookie("", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message, "retryable": false})
}
