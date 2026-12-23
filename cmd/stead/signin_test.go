package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
	"github.com/nickspopov/stead/internal/service"
)

// fakeLogin stands in for provider/login.mjs --events: the file "mode" beside it chooses what happens after "waiting".
const fakeLogin = `import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
const file = (name) => new URL(name, import.meta.url);
const mode = readFileSync(file("mode"), "utf8");
writeFileSync(file("args"), process.argv.slice(2).join(" "));
const emit = (event) => process.stdout.write(JSON.stringify(event) + "\n");
const end = () => { emit({ event: "failed", reason: "cancelled" }); process.exit(1); };
process.on("SIGTERM", end);
process.stdin.on("data", (d) => appendFileSync(file("input"), d));
process.stdin.on("end", end);
process.stderr.write("https://claude.ai/oauth/authorize?state=PRIVATE\n");
emit({ event: "waiting", code: "ABCD-1234" });
if (mode === "done") { emit({ event: "saving" }); emit({ event: "done" }); process.exit(0); }
if (mode === "exists") { emit({ event: "failed", reason: "exists" }); process.exit(1); }
if (mode === "crash") process.exit(3);
if (mode === "garbage") process.stdout.write("https://claude.ai/oauth/authorize?state=PRIVATE\n");
if (mode === "unknown") emit({ event: "failed", reason: "https://claude.ai/PRIVATE" });
`

func newFakeSignIn(t *testing.T) (*signIn, func(mode string), string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	repo := t.TempDir()
	provider := filepath.Join(repo, "provider")
	if err = os.Mkdir(provider, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(provider, "login.mjs"), []byte(fakeLogin), 0600); err != nil {
		t.Fatal(err)
	}
	s := newSignIn(node, "python3", repo, filepath.Join(t.TempDir(), "auth", "providers.json"))
	t.Cleanup(s.Close)
	return s, func(mode string) {
		if err := os.WriteFile(filepath.Join(provider, "mode"), []byte(mode), 0600); err != nil {
			t.Fatal(err)
		}
	}, provider
}

func signInUntil(t *testing.T, s *signIn, state string) localapi.SignIn {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got := s.State(); got.State == state {
			return got
		} else if time.Now().After(end) {
			t.Fatalf("sign-in is %+v, want %s", got, state)
		}
	}
}

func TestSignInRunsOneLoginAndReportsOnlyItsStage(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	s, mode, dir := newFakeSignIn(t)
	if got := s.State(); got.State != localapi.SignInIdle || len(got.Providers) != 2 || got.Providers[0].Usable || got.Providers[1].Usable {
		t.Fatalf("before the first login: %+v", got)
	}
	mode("wait")
	first, err := s.Start("openai-codex", false)
	if err != nil || first.ID == "" || first.Provider != "openai-codex" {
		t.Fatalf("start: %+v %v", first, err)
	}
	if got := signInUntil(t, s, localapi.SignInWaiting); got.Code != "ABCD-1234" || got.ID != first.ID {
		t.Fatalf("waiting: %+v", got)
	}
	if _, err = s.Start("anthropic", false); !errors.Is(err, apiserver.ErrSignInRunning) {
		t.Fatalf("a second login: %v", err)
	}
	if _, err = s.Cancel("another"); !errors.Is(err, apiserver.ErrSignInNotFound) {
		t.Fatalf("cancel of another login: %v", err)
	}
	if _, err = s.Open(first.ID); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if input, _ := os.ReadFile(filepath.Join(dir, "input")); string(input) == "open\n" {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the login was not asked to open the browser again: %q", input)
		}
	}
	if _, err = s.Cancel(first.ID); err != nil {
		t.Fatal(err)
	}
	if got := signInUntil(t, s, localapi.SignInFailed); got.Reason != "cancelled" || got.Code != "" || got.FinishedAt == nil {
		t.Fatalf("cancelled: %+v", got)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if want := "--provider codex --auth-file " + s.authFile + " --events"; string(args) != want {
		t.Fatalf("arguments %q, want %q", args, want)
	}

	for outcome, reason := range map[string]string{"exists": "exists", "crash": "failed", "garbage": "failed", "unknown": "failed"} {
		mode(outcome)
		if _, err = s.Start("anthropic", false); err != nil {
			t.Fatal(err)
		}
		got := signInUntil(t, s, localapi.SignInFailed)
		if data, _ := json.Marshal(got); got.Reason != reason || strings.Contains(string(data), "PRIVATE") {
			t.Fatalf("%s: %s", outcome, data)
		}
	}

	mode("done")
	if _, err = s.Start("anthropic", true); err != nil {
		t.Fatal(err)
	}
	if got := signInUntil(t, s, localapi.SignInDone); got.Reason != "" || got.FinishedAt == nil {
		t.Fatalf("done: %+v", got)
	}
	if args, _ = os.ReadFile(filepath.Join(dir, "args")); !strings.HasSuffix(string(args), " --events --replace") {
		t.Fatalf("arguments of a replacement: %q", args)
	}
	if _, err = s.Start("kimi-coding", false); !errors.Is(err, apiserver.ErrSignInProvider) {
		t.Fatalf("provider without a login: %v", err)
	}

	// The host stops: the login ends before it saves.
	mode("wait")
	if _, err = s.Start("anthropic", false); err != nil {
		t.Fatal(err)
	}
	signInUntil(t, s, localapi.SignInWaiting)
	s.Close()
	if got := s.State(); got.State != localapi.SignInFailed || got.Reason != "cancelled" {
		t.Fatalf("after the host stopped: %+v", got)
	}
	if _, err = s.Start("anthropic", false); err == nil {
		t.Fatal("a login started in a stopping host")
	}
}

func TestSignInTellsStoredAndUsable(t *testing.T) {
	s, mode, _ := newFakeSignIn(t)
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-key")
	if got := s.State().Providers[0]; got.Stored || !got.Usable {
		t.Fatalf("an API key: %+v", got)
	}
	t.Setenv("ANTHROPIC_API_KEY", "")
	if err := os.Mkdir(filepath.Dir(s.authFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.authFile, []byte(`{"version":1,"codex":{"access":"PRIVATE"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := s.State()
	if data, _ := json.Marshal(got); got.Providers[0].Usable || !got.Providers[1].Stored || !got.Providers[1].Usable || strings.Contains(string(data), "PRIVATE") {
		t.Fatalf("a stored ChatGPT login: %s", data)
	}
	// Storage that cannot be trusted is unknown, not "not signed in"; a login into it is refused.
	if err := os.Chmod(s.authFile, 0644); err != nil {
		t.Fatal(err)
	}
	if got = s.State(); len(got.Providers) != 0 {
		t.Fatalf("unsafe storage: %+v", got)
	}
	mode("done")
	if got, err := s.Start("anthropic", true); err != nil || got.State != localapi.SignInFailed || got.Reason != "storage" {
		t.Fatalf("login into unsafe storage: %+v %v", got, err)
	}
}

func TestSignInModelsAreThoseOfTheInstaller(t *testing.T) {
	setup, err := os.ReadFile("../../scripts/stead-setup")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^MODELS = .*$`).FindString(string(setup))
	for _, p := range signInProviders {
		if !strings.Contains(line, `"`+p.provider+`": "`+p.model+`"`) {
			t.Fatalf("%s starts with %s, the installer has %s", p.provider, p.model, line)
		}
	}
}

// A host serves the sign-in while no agent runs, on its socket only.
func TestHostServesSignInWithoutARunningAgent(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Mode: "unsupported"}})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	defer func() { cancel(); <-errc }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if status, err := service.ReadStatus(root); err == nil && status.State == "running" {
			break
		} else if time.Now().After(end) {
			t.Fatalf("host: %+v %v", status, err)
		}
	}
	code, body := rawGet(t, newAPIClient(t, root), "/v1/signin")
	var state localapi.SignIn
	if code != http.StatusOK || json.Unmarshal([]byte(body), &state) != nil || state.State != localapi.SignInIdle || len(state.Providers) != 2 {
		t.Fatalf("sign-in on the socket: %d %s", code, body)
	}
	gateway := apiserver.NewHostGatewayHandler(h.apiConfig())
	for _, route := range [][2]string{{"GET", "/v1/signin"}, {"POST", "/v1/signin"}, {"POST", "/v1/signin/x/cancel"}, {"POST", "/v1/signin/x/open"}} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest(route[0], route[1], strings.NewReader(`{"provider":"anthropic"}`)))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%v on the gateway: %d %s", route, w.Code, w.Body)
		}
	}
	if h.signIn.State().State != localapi.SignInIdle {
		t.Fatal("the gateway started a login")
	}
}

// A stopping host ends the login at once, not after the agents, which can take long.
func TestStoppingHostEndsTheSignInBeforeItsAgents(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Mode: "unsupported"}})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	s, mode, _ := newFakeSignIn(t)
	mode("wait")
	h.signIn = s
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.wg.Add(1) // an agent that is slow to stop
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if status, err := service.ReadStatus(root); err == nil && status.State == "running" {
			break
		} else if time.Now().After(end) {
			t.Fatalf("host: %+v %v", status, err)
		}
	}
	if _, err = s.Start("anthropic", false); err != nil {
		t.Fatal(err)
	}
	signInUntil(t, s, localapi.SignInWaiting)
	cancel()
	if got := signInUntil(t, s, localapi.SignInFailed); got.Reason != "cancelled" {
		t.Fatalf("after the stop: %+v", got)
	}
	select {
	case err = <-errc:
		t.Fatalf("the host did not wait for its agent: %v", err)
	default:
	}
	h.wg.Done()
	<-errc
}
