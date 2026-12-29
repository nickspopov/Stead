package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
	"github.com/nickspopov/stead/internal/phonegateway"
	"github.com/nickspopov/stead/internal/profiles"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/slack"
)

// hostConfig is <root>/host.json: installation-wide settings. These fields are
// read only from here in host mode; the same fields in a profile config.json are ignored.
type hostConfig struct {
	// Python and Node are optional: unset means the ones inside Repository (bundledRuntime).
	Python        string `json:"python,omitempty"`
	Node          string `json:"node,omitempty"`
	Repository    string `json:"repository"`
	BridgeScript  string `json:"bridgeScript,omitempty"`
	ClaudeCommand string `json:"claudeCommand,omitempty"`
	AgyCommand    string `json:"agyCommand,omitempty"`
	// DefaultAgent serves the daemon-wide routes (/v1/info, /v1/models, ...); "" is "default".
	DefaultAgent string `json:"defaultAgent,omitempty"`
	// Web is the gateway for every profile; its device tokens are <root>/web-tokens.json.
	Web *webConfig `json:"web,omitempty"`
}

// profileSlackConfig is config.json "slack". Token references name where the
// host reads a profile's Slack tokens; only "keychain:SERVICE" is supported.
type profileSlackConfig struct {
	BotTokenRef string `json:"botTokenRef,omitempty"`
	AppTokenRef string `json:"appTokenRef,omitempty"`
	// Command is the owner's slash command; "" is "/<id>", "/stead" for the default profile.
	Command string `json:"command,omitempty"`
	// ChannelMentionOnly: plain owner channel messages do not wake the agent; nil is
	// true except for the default profile, which keeps answering them.
	ChannelMentionOnly *bool `json:"channelMentionOnly,omitempty"`
}

// slackCommand is the profile's slash command (see profileSlackConfig.Command).
func slackCommand(id string, c config) string {
	switch {
	case c.Slack != nil && c.Slack.Command != "":
		return c.Slack.Command
	case id == localapi.DefaultProfile:
		return "/stead"
	}
	return "/" + id
}

func slackChannelMentionOnly(id string, c config) bool {
	if c.Slack != nil && c.Slack.ChannelMentionOnly != nil {
		return *c.Slack.ChannelMentionOnly
	}
	return id != localapi.DefaultProfile
}

// Profile lifecycle states, also localapi.Profile.State.
const (
	profileStarting = "starting"
	profileRunning  = "running"
	profileStopped  = "stopped"
	profileFailed   = "failed"
)

var profileIDPattern = profiles.IDPattern

// defaultRoot is $STEAD_ROOT, else ~/.stead.
func defaultRoot() string {
	if root := os.Getenv("STEAD_ROOT"); root != "" {
		return root
	}
	return filepath.Join(os.Getenv("HOME"), ".stead")
}

func hostCommand(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "start", "stop", "restart", "uninstall":
			return hostServiceCommand(args[0], args[1:], os.Stdout, os.Stderr)
		}
	}
	timestampStderr() // service logs
	flags := flag.NewFlagSet("host", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), hostUsage) }
	root := flags.String("root", defaultRoot(), "Stead root holding host.json and agents/<id>/")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	h, err := newHost(*root)
	if err != nil {
		return err
	}
	return h.run(ctx, stop)
}

func hostedRoot(home string) (string, bool) { return service.HostedRoot(home) }

// steadHost is one process serving every profile under a root.
type steadHost struct {
	root     string
	config   hostConfig
	authFile string // provider logins shared by every profile (providerAuthFile)
	// slackTokens resolves a configured profile's Slack tokens (see slackConfigured).
	slackTokens func(ctx context.Context, id string, c config) (bot, app string, err error)
	slackAPIURL string        // "" is Slack's production API
	slackRetry  time.Duration // first delay before re-running a failed Slack transport
	web         hostWeb
	signIn      *signIn // the login every profile shares
	phone       *phonegateway.Service

	ctx context.Context // the host's lifetime; each profile runs under a child context
	// ops serialises lifecycle operations (create, rename, archive, start, stop).
	ops sync.Mutex

	mu       sync.Mutex
	profiles map[string]*hostProfile
	order    []string
	changed  chan struct{} // closed and replaced by notify
	wg       sync.WaitGroup
}

func newHost(root string) (*steadHost, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	c, err := readHostConfig(absolute)
	if err != nil {
		return nil, err
	}
	authFile, err := providerAuthFile(absolute)
	if err != nil {
		return nil, err
	}
	slackURL, err := slackAPIURL()
	if err != nil {
		return nil, err
	}
	h := &steadHost{root: absolute, config: c, authFile: authFile, slackTokens: resolveSlackTokens, slackAPIURL: slackURL, slackRetry: 5 * time.Second, web: hostWeb{retry: webRetry}, signIn: newSignIn(c.Node, c.Python, c.Repository, authFile), profiles: map[string]*hostProfile{}, changed: make(chan struct{})}
	h.phone, err = phonegateway.New(phonegateway.Config{Root: absolute, API: apiserver.NewHostGatewayHandler(h.apiConfig()),
		Ready: func() bool { return h.primary(true) != nil }})
	return h, err
}

// slackAPIURL is $STEAD_SLACK_API_URL, the Slack Web API base for a fake
// server; "" is Slack's production API. apps.connections.open on that server
// supplies the Socket Mode WebSocket URL.
func slackAPIURL() (string, error) {
	raw := os.Getenv("STEAD_SLACK_API_URL")
	if raw == "" {
		return "", nil
	}
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("STEAD_SLACK_API_URL must be an absolute http(s) URL, got %q", raw)
	}
	return raw, nil
}

// hostProfile is one profile's lifecycle inside the host.
type hostProfile struct {
	id, home string
	notify   func() // tells event streams that the profile list changed

	mu       sync.Mutex
	config   config
	slack    *slackSlot // nil when the profile has no Slack transport
	state    string
	err      string
	api      http.Handler
	gateway  http.Handler // api without the Unix guard, for the web gateway
	instance string       // event instance of the running runtime
	runtime  *daemonRuntime
	cancel   context.CancelFunc // stops the current run
	done     chan struct{}      // closed when the current run has released the profile
}

func (p *hostProfile) set(state, err string) {
	p.mu.Lock()
	p.state, p.err = state, err
	if state != profileRunning {
		p.api, p.gateway, p.runtime = nil, nil, nil
	}
	p.mu.Unlock()
	p.notify()
}

func (p *hostProfile) name() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nameLocked()
}

func (p *hostProfile) nameLocked() string { return profileName(p.id, p.config.Name) }

// profileName is the display name: config "name", else "Stead" for default, else the capitalised id.
func profileName(id, configured string) string {
	switch {
	case configured != "":
		return configured
	case id == localapi.DefaultProfile:
		return "Stead"
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

func (p *hostProfile) view() localapi.Profile {
	p.mu.Lock()
	state, err, runtime, slot, c, name := p.state, p.err, p.runtime, p.slack, p.config, p.nameLocked()
	p.mu.Unlock()
	view := localapi.Profile{ID: p.id, Name: name, Mode: localapi.ModeHarness, State: state, Error: err}
	if c.Provider != "" || c.Model != "" {
		view.Model = c.Provider + "/" + c.Model
	}
	if runtime != nil {
		provider, model, _ := runtime.engine.DefaultModel()
		view.Model = provider + "/" + model
	}
	if slot != nil {
		view.Slack = slot.status()
	}
	return view
}

// scan loads every agents/<id>/config.json. It never creates a profile home.
func (h *steadHost) scan() error {
	entries, err := os.ReadDir(filepath.Join(h.root, "agents"))
	if err != nil {
		return fmt.Errorf("scan profiles: %w", err)
	}
	for _, entry := range entries {
		home := filepath.Join(h.root, "agents", entry.Name())
		if _, err := os.Lstat(filepath.Join(home, "config.json")); !entry.IsDir() || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !profileIDPattern.MatchString(entry.Name()) {
			fmt.Fprintf(os.Stderr, "stead host: skipping %s: profile id must match %s\n", home, profileIDPattern)
			continue
		}
		p := &hostProfile{id: entry.Name(), home: home, notify: h.notify}
		p.state, p.err, p.config = loadProfileConfig(home)
		h.profiles[p.id] = p
		h.order = append(h.order, p.id)
	}
	if id := h.config.DefaultAgent; id != "" && h.profiles[id] == nil {
		return fmt.Errorf("host.json: defaultAgent %q is not a profile under %s", id, filepath.Join(h.root, "agents"))
	}
	h.sortOrder()
	return nil
}

// sortOrder puts default first, then ids in order; callers own h.order.
func (h *steadHost) sortOrder() {
	sort.Slice(h.order, func(i, j int) bool {
		a, b := h.order[i], h.order[j]
		if (a == localapi.DefaultProfile) != (b == localapi.DefaultProfile) {
			return a == localapi.DefaultProfile
		}
		return a < b
	})
}

// loadProfileConfig reads a profile's config.json: state "starting", or
// "failed" with the reason.
func loadProfileConfig(home string) (state, reason string, c config) {
	info, err := os.Lstat(filepath.Join(home, "config.json"))
	var data []byte
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err == nil {
		data, err = os.ReadFile(filepath.Join(home, "config.json"))
	}
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	if err == nil && c.Mode != "" && c.Mode != localapi.ModeHarness {
		err = fmt.Errorf("mode %q is not supported; the only mode is %q", c.Mode, localapi.ModeHarness)
	}
	if err != nil {
		return profileFailed, "config.json: " + err.Error(), c
	}
	if c.Web != nil {
		fmt.Fprintf(os.Stderr, "stead host: %s: config \"web\" is ignored; stead host serves the web gateway from host.json\n", home)
	}
	return profileStarting, "", c
}

// run owns the root until ctx ends or a stop/restart request arrives.
func (h *steadHost) run(ctx context.Context, stop func()) error {
	h.ctx = ctx
	owner, err := service.Acquire(h.root)
	if err != nil {
		return err
	}
	defer owner.Close()
	defer h.signIn.Close() // before another host can own the root
	defer context.AfterFunc(ctx, h.signIn.cancel)()
	if owner.CurrentStatus().Intent == "stopped" {
		return errors.New("host is intentionally stopped; use stead-service start explicitly")
	}
	if err = h.scan(); err != nil {
		return err
	}
	api := h.apiConfig()
	controls := service.Controls{Stop: stop, Restart: stop, ConnContext: localapi.ConnContext,
		Status: func(context.Context) (any, error) {
			details := map[string]any{"mode": "host", "profiles": h.list()}
			if web := h.web.status(); web != nil {
				details["web"] = web
			}
			return details, nil
		},
		API: apiserver.NewHostHandler(api)}
	// Before control listens, so that no request sees or changes a pairing that is not read yet.
	h.phone.Start(ctx)
	defer h.phone.Close()
	// Lifecycle requests may arrive once control listens; h.ops makes them wait
	// until every initial launch is registered (not composed).
	h.ops.Lock()
	if err = owner.StartControl(ctx, controls); err != nil {
		h.ops.Unlock()
		return err
	}
	if web := h.config.Web; web != nil && web.Listen != "" {
		gateway := apiserver.NewHostGatewayHandler(api)
		webCtx, closeWeb := context.WithCancel(ctx)
		stopped := h.web.serve(webCtx, web.Listen, func() (*http.Server, error) {
			return startWeb(*web, h.root, h.config.Repository, gateway)
		})
		defer func() { closeWeb(); <-stopped }()
	}
	var composed sync.WaitGroup
	for _, p := range h.snapshot() {
		if p.view().State == profileStarting {
			composed.Add(1)
			h.launch(p, false, composed.Done)
		}
	}
	h.ops.Unlock()
	// Ready only after every profile left "starting" (running, stopped or failed).
	if wait(ctx, &composed, 0) {
		if err = owner.WriteStatus(service.Status{Mode: "host", State: "running"}); err != nil {
			return err
		}
	}
	<-ctx.Done()
	// A launch adds to h.wg under h.mu only while h.ctx is live; once this lock
	// is passed no Add can race the Wait below.
	h.mu.Lock()
	h.mu.Unlock()
	if !wait(context.Background(), &h.wg, 30*time.Second) {
		return errors.New("profiles did not stop within 30s")
	}
	if owner.CurrentStatus().Intent == "stopped" {
		return nil
	}
	return errors.New("service restart requested")
}

func (h *steadHost) apiConfig() apiserver.HostConfig {
	return apiserver.HostConfig{Profiles: h.list, Handler: h.handler, Primary: h.primary, Lifecycle: h, Sources: h.sources, Changed: h.changes, SignIn: h.signIn, Phones: h.phone}
}

// wait reports whether wg finished before ctx ended or the timeout (0: none) passed.
func wait(ctx context.Context, wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	var expired <-chan time.Time
	if timeout > 0 {
		expired = time.After(timeout)
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
	case <-expired:
	}
	return false
}

// notify wakes every event stream waiting on changes.
func (h *steadHost) notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *steadHost) changes() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changed
}

func (h *steadHost) get(id string) *hostProfile {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profiles[id]
}

func (h *steadHost) snapshot() []*hostProfile {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*hostProfile, 0, len(h.order))
	for _, id := range h.order {
		out = append(out, h.profiles[id])
	}
	return out
}

func (h *steadHost) list() []localapi.Profile {
	profiles := h.snapshot()
	out := make([]localapi.Profile, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, p.view())
	}
	return out
}

func (h *steadHost) sources() []apiserver.EventSource {
	var out []apiserver.EventSource
	for _, p := range h.snapshot() {
		p.mu.Lock()
		if p.runtime != nil {
			out = append(out, apiserver.EventSource{ProfileID: p.id, Instance: p.instance, Hub: p.runtime.hub})
		}
		p.mu.Unlock()
	}
	return out
}

func (h *steadHost) handler(id string, network bool) (http.Handler, string, bool) {
	p := h.get(id)
	if p == nil {
		return nil, "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if network {
		return p.gateway, p.state, true
	}
	return p.api, p.state, true
}

// primary is defaultAgent ("default" when unset) if it runs, else the first running profile.
func (h *steadHost) primary(network bool) http.Handler {
	id := h.config.DefaultAgent
	if id == "" {
		id = localapi.DefaultProfile
	}
	if api, _, _ := h.handler(id, network); api != nil {
		return api
	}
	for _, p := range h.snapshot() {
		if api, _, _ := h.handler(p.id, network); api != nil {
			return api
		}
	}
	return nil
}

// launch runs p under its own context; explicit (an API start) ignores a
// persisted stopped intent. composed is called once p leaves "starting".
func (h *steadHost) launch(p *hostProfile, explicit bool, composed func()) {
	h.mu.Lock()
	if h.ctx.Err() != nil { // the host is shutting down
		h.mu.Unlock()
		composed()
		return
	}
	h.wg.Add(1)
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	p.mu.Lock()
	p.cancel, p.done = cancel, done
	p.mu.Unlock()
	p.set(profileStarting, "")
	go func() {
		defer close(done)
		defer cancel()
		h.runProfile(ctx, p, explicit, composed)
	}()
}

// runProfile composes and serves one profile until ctx ends. A failure or a
// panic in this goroutine marks only this profile failed; the host and the
// other profiles keep running. composed is called once the profile leaves "starting".
func (h *steadHost) runProfile(ctx context.Context, p *hostProfile, explicit bool, composed func()) {
	defer h.wg.Done()
	var once sync.Once
	leaveStarting := func() { once.Do(composed) }
	defer leaveStarting()
	var owner *service.Owner
	var d *daemonRuntime
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintf(os.Stderr, "stead host: profile %s panicked: %v\n%s", p.id, v, debug.Stack())
			p.set(profileFailed, fmt.Sprintf("panic: %v", v))
		}
		if d != nil {
			d.Close()
		}
		if owner != nil {
			owner.Close()
		}
	}()
	fail := func(err error) {
		if ctx.Err() != nil {
			p.set(profileStopped, "")
			return
		}
		p.set(profileFailed, err.Error())
	}
	owner, err := service.Acquire(p.home)
	if err != nil {
		fail(err)
		return
	}
	if !explicit && owner.CurrentStatus().Intent == "stopped" {
		p.set(profileStopped, "")
		return
	}
	p.mu.Lock()
	c, name := p.config, p.nameLocked()
	p.mu.Unlock()
	h.config.apply(&c)
	var slot *slackSlot
	if slackConfigured(p.id, c) {
		slot = &slackSlot{}
	}
	p.mu.Lock()
	p.slack = slot
	p.mu.Unlock()
	d = &daemonRuntime{command: "host", home: p.home, config: c, owner: owner, root: h.root, profile: p.id, system: systemPrompt(name, slackCommand(p.id, c), slot != nil, false), childSystem: systemPrompt(name, slackCommand(p.id, c), slot != nil, true), residentSystem: residentSystemPrompt(name, slackCommand(p.id, c), slot != nil),
		authFile: h.authFile, slackSlot: slot}
	if err = d.compose(ctx); err != nil {
		fail(err)
		return
	}
	apiConfig, err := d.apiConfig(func() string {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.state
	})
	if err != nil {
		fail(err)
		return
	}
	api, err := apiserver.NewHandler(apiConfig)
	if err != nil {
		fail(err)
		return
	}
	gateway, err := apiserver.NewGatewayHandler(apiConfig)
	if err != nil {
		fail(err)
		return
	}
	if err = d.startWork(ctx); err != nil {
		fail(err)
		return
	}
	if err = owner.WriteStatus(service.Status{Mode: "host", State: profileRunning, Intent: "running"}); err != nil {
		fail(err)
		return
	}
	p.mu.Lock()
	p.state, p.err, p.api, p.gateway, p.instance, p.runtime = profileRunning, "", api, gateway, apiConfig.Instance, d
	p.mu.Unlock()
	p.notify()
	leaveStarting()
	if slot != nil {
		h.runSlack(ctx, p.id, slot, d)
	}
	<-ctx.Done()
	p.set(profileStopped, "")
}

// Create implements apiserver.Lifecycle: profiles.Create, then start it.
func (h *steadHost) Create(ctx context.Context, request localapi.ProfileCreateRequest) (localapi.Profile, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	id, err := profiles.Create(ctx, h.root, profiles.CreateOptions{ID: request.ID, Name: request.Name, Role: request.Role, Model: request.Model, From: request.From, Copy: request.Copy})
	if err != nil {
		return localapi.Profile{}, err
	}
	p := &hostProfile{id: id, home: profiles.Home(h.root, id), notify: h.notify}
	p.state, p.err, p.config = loadProfileConfig(p.home)
	h.mu.Lock()
	h.profiles[id] = p
	h.order = append(h.order, id)
	h.sortOrder()
	h.mu.Unlock()
	if p.state == profileStarting {
		h.launch(p, true, func() {})
	} else {
		h.notify()
	}
	return p.view(), nil
}

// Rename implements apiserver.Lifecycle; the system prompt follows at the next start.
func (h *steadHost) Rename(id, name string) (localapi.Profile, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	p := h.get(id)
	if p == nil {
		return localapi.Profile{}, fmt.Errorf("%w: %s", profiles.ErrNotFound, id)
	}
	if err := profiles.Rename(h.root, id, name); err != nil {
		return localapi.Profile{}, err
	}
	p.mu.Lock()
	p.config.Name = strings.TrimSpace(name)
	p.mu.Unlock()
	p.notify()
	return p.view(), nil
}

// Archive implements apiserver.Lifecycle: only a stopped or failed profile moves.
func (h *steadHost) Archive(id string) (string, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	p := h.get(id)
	if p == nil {
		return "", fmt.Errorf("%w: %s", profiles.ErrNotFound, id)
	}
	if state := p.view().State; state == profileStarting || state == profileRunning {
		return "", fmt.Errorf("%w: %s", profiles.ErrRunning, id)
	}
	archive, err := profiles.Archive(h.root, id, time.Now())
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	delete(h.profiles, id)
	h.order = slices.DeleteFunc(h.order, func(o string) bool { return o == id })
	h.mu.Unlock()
	h.notify()
	return archive, nil
}

// Start implements apiserver.Lifecycle; it rereads config.json first.
func (h *steadHost) Start(id string) (localapi.Profile, bool, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	return h.start(id)
}

func (h *steadHost) start(id string) (localapi.Profile, bool, error) {
	p := h.get(id)
	if p == nil {
		return localapi.Profile{}, false, fmt.Errorf("%w: %s", profiles.ErrNotFound, id)
	}
	if state := p.view().State; state == profileStarting || state == profileRunning {
		return p.view(), false, nil
	}
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		default: // a timed-out stop: the previous run still holds the profile
			return localapi.Profile{}, false, fmt.Errorf("%w: %s is still stopping", profiles.ErrRunning, id)
		}
	}
	state, reason, c := loadProfileConfig(p.home)
	p.mu.Lock()
	p.config = c
	p.mu.Unlock()
	if state == profileFailed {
		p.set(profileFailed, reason)
		return p.view(), false, nil
	}
	h.launch(p, true, func() {})
	return p.view(), true, nil
}

// Stop implements apiserver.Lifecycle and persists the stopped intent.
func (h *steadHost) Stop(id string) (localapi.Profile, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	p, err := h.stop(id)
	if err != nil {
		return localapi.Profile{}, err
	}
	// The run released the profile lock; take it to record the intent.
	owner, err := service.Acquire(p.home)
	if errors.Is(err, service.ErrOwned) {
		return localapi.Profile{}, fmt.Errorf("%w: %s is owned by another process", profiles.ErrRunning, id)
	}
	if err != nil {
		return localapi.Profile{}, err
	}
	err = owner.WriteStatus(service.Status{Mode: "host", State: profileStopped, Intent: "stopped"})
	if closeErr := owner.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return localapi.Profile{}, err
	}
	if p.view().State == profileFailed {
		p.set(profileStopped, "")
	}
	return p.view(), nil
}

// Restart implements apiserver.Lifecycle: stop, then start with a fresh runtime.
// It starts a profile that the owner had stopped as well.
func (h *steadHost) Restart(id string) (localapi.Profile, error) {
	h.ops.Lock()
	defer h.ops.Unlock()
	if _, err := h.stop(id); err != nil {
		return localapi.Profile{}, err
	}
	p, _, err := h.start(id)
	return p, err
}

// stop cancels the profile's run and waits until it released the profile.
func (h *steadHost) stop(id string) (*hostProfile, error) {
	p := h.get(id)
	if p == nil {
		return nil, fmt.Errorf("%w: %s", profiles.ErrNotFound, id)
	}
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()
	if cancel == nil {
		return p, nil
	}
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("profile %s did not stop within 30s", id)
	}
	return p, nil
}

// slackConfigured: Slack IDs plus token references, or for the default
// profile only, the launcher's SLACK_* process env.
func slackConfigured(id string, c config) bool {
	if c.OwnerUserID == "" || c.WorkspaceID == "" {
		return false
	}
	if c.Slack != nil && (c.Slack.BotTokenRef != "" || c.Slack.AppTokenRef != "") {
		return true
	}
	return id == localapi.DefaultProfile && (os.Getenv("SLACK_BOT_TOKEN") != "" || os.Getenv("SLACK_APP_TOKEN") != "")
}

// runSlack resolves the tokens and runs the profile's Slack transport, again
// with backoff after every failure, until ctx ends.
func (h *steadHost) runSlack(ctx context.Context, id string, slot *slackSlot, d *daemonRuntime) {
	c := d.config
	delay := h.slackRetry
	for {
		started := time.Now()
		bot, app, err := h.slackTokens(ctx, id, c)
		if err == nil {
			var svc *slack.Service
			svc, err = slack.New(slack.Config{BotToken: bot, AppToken: app, OwnerUserID: c.OwnerUserID, WorkspaceID: c.WorkspaceID, PeerUserIDs: c.SlackPeerUserIDs, DBPath: filepath.Join(d.home, "slack.sqlite"), ArtifactDir: filepath.Join(d.home, "artifacts"), APIURL: h.slackAPIURL,
				Command: slackCommand(id, c), ChannelMentionOnly: slackChannelMentionOnly(id, c), ConnectionChanged: h.notify}, d.engine)
			if err == nil {
				slot.attach(svc)
				err = svc.Run(ctx)
				slot.attach(nil)
				svc.Close()
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("Slack transport stopped")
		}
		if time.Since(started) > time.Minute {
			delay = h.slackRetry
		}
		slot.failed(err)
		h.notify()
		fmt.Fprintf(os.Stderr, "stead host: profile %s Slack failed, retrying in %s: %v\n", id, delay, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 5*time.Minute)
	}
}

// resolveSlackTokens reads a profile's token references. Process env is used
// only by the default profile (the current launcher exports SLACK_* for it).
func resolveSlackTokens(ctx context.Context, id string, c config) (string, string, error) {
	if c.Slack != nil && (c.Slack.BotTokenRef != "" || c.Slack.AppTokenRef != "") {
		bot, err := resolveSecretRef(ctx, c.Slack.BotTokenRef)
		if err != nil {
			return "", "", err
		}
		app, err := resolveSecretRef(ctx, c.Slack.AppTokenRef)
		return bot, app, err
	}
	if id == localapi.DefaultProfile {
		return os.Getenv("SLACK_BOT_TOKEN"), os.Getenv("SLACK_APP_TOKEN"), nil
	}
	return "", "", nil
}

// Reference errors are fixed strings: a reference field may hold a pasted token.
var (
	errSecretRefMalformed   = errors.New("Slack token reference is malformed; want keychain:SERVICE")
	errSecretRefUnavailable = errors.New("Slack token reference: Keychain item unavailable")
)

func resolveSecretRef(ctx context.Context, ref string) (string, error) {
	item, ok := strings.CutPrefix(ref, "keychain:")
	if !ok || item == "" {
		return "", errSecretRefMalformed
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, securityTool, "find-generic-password", "-s", item, "-w").Output()
	if err != nil {
		return "", errSecretRefUnavailable
	}
	return strings.TrimSpace(string(out)), nil
}

// slackSlot forwards host.Host Slack callbacks to the profile's current Slack
// service, which the host recreates after each transport failure.
type slackSlot struct {
	mu      sync.Mutex
	service *slack.Service
	err     string
}

var errSlackDown = errors.New("Slack transport is not connected")

func (s *slackSlot) attach(svc *slack.Service) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.service = svc
}

func (s *slackSlot) failed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err.Error()
}

func (s *slackSlot) current() *slack.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.service
}

// status keeps the last error until the transport connects again.
func (s *slackSlot) status() *localapi.ProfileSlack {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := &localapi.ProfileSlack{Configured: true}
	if s.service != nil && s.service.Connected() {
		status.Connected, s.err = true, ""
	}
	status.Error = s.err
	return status
}

func (s *slackSlot) deliver(ctx context.Context, conversation, text, dedupKey string) error {
	if svc := s.current(); svc != nil {
		return svc.Enqueue(ctx, conversation, text, dedupKey)
	}
	return host.ErrTransportDisabled
}

func (s *slackSlot) sendFile(ctx context.Context, conversation, path, title string) error {
	if svc := s.current(); svc != nil {
		return svc.SendConversationFile(ctx, conversation, path, title)
	}
	return errSlackDown
}

func (s *slackSlot) stop(conversation string) error {
	if svc := s.current(); svc != nil {
		return svc.Stop(conversation)
	}
	return host.ErrTransportDisabled
}

func (s *slackSlot) call(ctx context.Context, conversation, method string, args json.RawMessage, write bool) (json.RawMessage, error) {
	if svc := s.current(); svc != nil {
		return svc.Call(ctx, conversation, method, args, write)
	}
	return nil, errSlackDown
}
