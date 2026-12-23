package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
)

// signInProviders are the providers of a subscription login: their name in
// provider/login.mjs and the auth file, and the model an agent starts with
// (scripts/stead-setup sets the same one after a login in the terminal).
var signInProviders = []struct{ provider, login, model string }{
	{"anthropic", "anthropic", "claude-opus-5-6"},
	{"openai-codex", "codex", "gpt-6.3-astra"},
}

var (
	signInReasons = []string{"cancelled", "timeout", "exists", "busy", "storage", "browser", "failed"}
	signInCode    = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
)

// signIn implements apiserver.SignIn: at most one login of this process, as a
// child that runs provider/login.mjs --events. The child opens the browser and
// saves the credential itself; neither its address nor the credential comes
// here, and nothing of a login is logged.
type signIn struct {
	node, python, repository, authFile string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu    sync.Mutex
	state localapi.SignIn
	stop  context.CancelFunc // of the running child
	stdin io.WriteCloser
}

func newSignIn(node, python, repository, authFile string) *signIn {
	ctx, cancel := context.WithCancel(context.Background())
	return &signIn{node: node, python: python, repository: repository, authFile: authFile, ctx: ctx, cancel: cancel, state: localapi.SignIn{State: localapi.SignInIdle}}
}

// Close stops a running login before it saves and waits for it.
func (s *signIn) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *signIn) State() localapi.SignIn {
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	state.Providers = []localapi.SignInProvider{}
	stored, err := storedProviders(filepath.Dir(s.authFile), s.authFile)
	if err != nil {
		return state // unknown is not "not signed in"
	}
	for _, p := range signInProviders {
		has := stored[p.login]
		key := p.provider == "anthropic" && strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != ""
		state.Providers = append(state.Providers, localapi.SignInProvider{Provider: p.provider, Stored: has, Usable: has || key, Model: p.model})
	}
	return state
}

func active(state localapi.SignIn) bool {
	return state.State == localapi.SignInStarting || state.State == localapi.SignInWaiting || state.State == localapi.SignInSaving
}

func (s *signIn) Start(provider string, replace bool) (localapi.SignIn, error) {
	at := slices.IndexFunc(signInProviders, func(p struct{ provider, login, model string }) bool { return p.provider == provider })
	if at < 0 {
		return localapi.SignIn{}, apiserver.ErrSignInProvider
	}
	if err := s.start(provider, signInProviders[at].login, replace); err != nil {
		return localapi.SignIn{}, err
	}
	return s.State(), nil
}

func (s *signIn) start(provider, login string, replace bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if active(s.state) {
		return apiserver.ErrSignInRunning
	}
	if s.ctx.Err() != nil {
		return errors.New("the host is stopping")
	}
	s.state = localapi.SignIn{ID: requestID("signin"), Provider: provider, State: localapi.SignInStarting}
	if err := prepareAuthFile(s.authFile); err != nil {
		s.finish("storage")
		return nil
	}
	args := []string{filepath.Join(s.repository, "provider", "login.mjs"), "--provider", login, "--auth-file", s.authFile, "--events"}
	if replace {
		args = append(args, "--replace")
	}
	ctx, stop := context.WithCancel(s.ctx)
	cmd := exec.CommandContext(ctx, s.node, args...)
	cmd.Env = operatorLoginEnvironment(s.python)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	stdin, err := cmd.StdinPipe()
	var stdout io.ReadCloser
	if err == nil {
		stdout, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stop()
		s.finish("failed")
		return nil
	}
	s.stop, s.stdin = stop, stdin
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer stop()
		reason := s.follow(stdout, stdin)
		cmd.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stop, s.stdin = nil, nil
		s.finish(reason)
	}()
	return nil
}

// finish ends the login: "" is done, else the reason of the failure. The caller holds mu.
func (s *signIn) finish(reason string) {
	now := time.Now().UTC()
	s.state.State, s.state.Reason, s.state.Code, s.state.FinishedAt = localapi.SignInDone, reason, "", &now
	if reason != "" {
		s.state.State = localapi.SignInFailed
	}
}

// follow applies the child's events until its last one and returns the outcome
// for finish. A child that ends without a last word has failed.
func (s *signIn) follow(stdout io.Reader, stdin io.Closer) string {
	defer stdin.Close()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(nil, 4096)
	for scanner.Scan() {
		var event struct{ Event, Code, Reason string }
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			return "failed"
		}
		switch event.Event {
		case "waiting":
			s.mu.Lock()
			s.state.State = localapi.SignInWaiting
			if signInCode.MatchString(event.Code) {
				s.state.Code = event.Code
			}
			s.mu.Unlock()
		case "saving":
			s.mu.Lock()
			s.state.State, s.state.Code = localapi.SignInSaving, ""
			s.mu.Unlock()
		case "done":
			return ""
		case "failed":
			if slices.Contains(signInReasons, event.Reason) {
				return event.Reason
			}
			return "failed"
		default:
			return "failed"
		}
	}
	return "failed"
}

// Cancel asks the child to stop; its last word tells whether it had saved already.
func (s *signIn) Cancel(id string) (localapi.SignIn, error) {
	return s.running(id, func() { s.stop() })
}

func (s *signIn) Open(id string) (localapi.SignIn, error) {
	return s.running(id, func() { io.WriteString(s.stdin, "open\n") })
}

func (s *signIn) running(id string, do func()) (localapi.SignIn, error) {
	s.mu.Lock()
	running := id != "" && s.state.ID == id && active(s.state)
	if running {
		do()
	}
	s.mu.Unlock()
	if !running {
		return localapi.SignIn{}, apiserver.ErrSignInNotFound
	}
	return s.State(), nil
}
