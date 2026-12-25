package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// updateEvent is the single Wails event that carries daemon updates to the page.
const updateEvent = "stead:update"

// App is the only object bound to JavaScript. Every exported method is callable
// from the page, so it exposes exactly the approved read and command calls of
// localclient plus a few guarded native actions (bindings_native.go: validated
// http/https OpenURL with confirmation, directory chooser). Nothing runs code or
// reads arbitrary files. app_test.go pins this method set.
type App struct {
	ctx        context.Context
	configPath string // remembered home, chosen by the owner in a dialog

	emit func(Update) // sends one envelope to the page

	notices      notifications
	boardWindows *boardWindowManager
	mu           sync.Mutex
	home         string // the attached root or single home
	root         bool   // home is a host root (host.json): one socket for every profile
	profile      string // profile to select first: set when a profile directory under a root was chosen
	generation   uint64 // bumped on every attach; scopes updates and responses
	client       *localclient.Client
	cancel       context.CancelFunc // stops the current event subscription
	state        string             // last connection state of the subscription
}

// HomeState tells the page which home the window is attached to and which
// connection generation is current.
type HomeState struct {
	Home         string `json:"home"`
	Root         bool   `json:"root,omitempty"`
	Profile      string `json:"profile,omitempty"`
	Generation   uint64 `json:"generation"`
	Connection   string `json:"connection,omitempty"` // connected|reconnecting; empty before the first answer
	Error        string `json:"error,omitempty"`
	BoardWindows bool   `json:"board_windows,omitempty"`
}

// Update is the envelope of one item of the event stream. Generation is the
// attach that produced it; ProfileID is the owning profile of the event, empty
// for connection states and resync, which concern the whole stream.
type Update struct {
	Generation uint64          `json:"generation"`
	ProfileID  string          `json:"profile_id,omitempty"`
	State      string          `json:"state,omitempty"` // connected|reconnecting
	Event      *localapi.Event `json:"event,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// Reply is the envelope of every data response: the generation of the client
// that answered and the profile it was scoped to (empty for daemon-wide calls).
type Reply[T any] struct {
	Generation uint64 `json:"generation"`
	ProfileID  string `json:"profile_id,omitempty"`
	Data       T      `json:"data"`
}

// codeStaleGeneration marks a response that finished after the window attached
// again; the page drops it.
const codeStaleGeneration = "stale_generation"

func newApp(home, configPath string) *App {
	a := &App{home: home, configPath: configPath}
	a.notices.init(configPath)
	a.boardWindows = newBoardWindowManager(newDefaultBoardWindowDriver(a))
	a.emit = func(u Update) { runtime.EventsEmit(a.ctx, updateEvent, u) }
	return a
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.mu.Lock()
	home := a.home
	a.mu.Unlock()
	if home == "" {
		home = a.rememberedHome()
	}
	if home == "" {
		home = defaultRoot()
	}
	if home != "" {
		_ = a.attach(home) // the page reads the error through Home()
	}
}

// shutdown only ends this window's subscription. The daemon, its runs and
// background work are not ours to stop.
func (a *App) shutdown(context.Context) {
	a.mu.Lock()
	a.notices.change++
	a.notices.enabled = false
	a.notices.resetHome()
	if a.cancel != nil {
		a.cancel()
	}
	a.mu.Unlock()
	a.boardWindows.shutdown()
}

func (a *App) rememberedHome() string {
	data, err := os.ReadFile(a.configPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// defaultRoot is ~/.stead when it is a host root, else "" (no guess).
func defaultRoot() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	root := filepath.Join(dir, ".stead")
	if !exists(filepath.Join(root, "host.json")) {
		return ""
	}
	return root
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// target is what a chosen directory attaches to: a host root (host.json, the
// socket of `stead host`), or a single home (config.json, `stead serve`). A profile
// directory <root>/agents/<id> of a host root maps to the root with <id> selected.
type target struct {
	dir     string
	root    bool
	profile string
}

func resolveHome(home string) (target, error) {
	if home == "" {
		return target{}, errors.New("no Stead root or agent home directory selected")
	}
	absolute, err := filepath.Abs(home)
	if err != nil {
		return target{}, err
	}
	if exists(filepath.Join(absolute, "host.json")) {
		return target{dir: absolute, root: true}, nil
	}
	if !exists(filepath.Join(absolute, "config.json")) {
		return target{}, fmt.Errorf("%s is neither an Stead root (no host.json) nor an agent home (no config.json)", absolute)
	}
	parent := filepath.Dir(absolute)
	if filepath.Base(parent) == "agents" && exists(filepath.Join(filepath.Dir(parent), "host.json")) {
		return target{dir: filepath.Dir(parent), root: true, profile: filepath.Base(absolute)}, nil
	}
	return target{dir: absolute}, nil
}

// attach connects to the daemon of home and starts forwarding its events.
// It never starts a daemon.
func (a *App) attach(home string) error {
	t, err := resolveHome(home)
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	if a.client != nil {
		a.client.Close()
		a.client = nil
	}
	a.home, a.root, a.profile = t.dir, t.root, t.profile
	if err != nil {
		a.home = home
	}
	a.generation++
	closing := a.boardWindows.setGeneration(a.generation)
	a.notices.resetHome()
	a.state = ""
	if err == nil {
		var client *localclient.Client
		client, err = localclient.New(t.dir)
		if err == nil {
			a.client = client
			ctx, cancel := context.WithCancel(a.ctx)
			a.cancel = cancel
			go a.forward(a.generation, client.Subscribe(ctx, ""))
		}
	}
	a.mu.Unlock()
	a.boardWindows.closeIDs(closing)
	return err
}

// forward emits the updates of one attach. An update that arrives after a
// later attach is dropped: the check and the emit happen under the lock that
// attach takes to bump the generation.
func (a *App) forward(generation uint64, updates <-chan localclient.Update) {
	for u := range updates {
		out := Update{Generation: generation, State: u.State, Event: u.Event}
		if u.Event != nil {
			out.ProfileID = u.Event.ProfileID
		}
		if u.Err != nil {
			out.Error = u.Err.Error()
		}
		var boardTargets []uint64
		var boardScript string
		a.mu.Lock()
		if a.generation == generation {
			if u.State != "" {
				// The page may load after the first update; Home() reports it then.
				a.state = u.State
			}
			if u.State == localclient.StateReconnecting {
				a.notices.cancelPreviews()
			}
			a.observeNotice(generation, u.Event)
			a.observeReminders(u)
			a.emit(out)
			boardTargets, boardScript = a.boardWindows.prepareBroadcast(out)
		}
		a.mu.Unlock()
		a.boardWindows.deliver(boardTargets, boardScript)
	}
}

func (a *App) current() (*localclient.Client, uint64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil {
		return nil, a.generation, errors.New("not connected to the agent: choose an Stead root or home directory")
	}
	return a.client, a.generation, nil
}

// Home reports the attached home and why attaching failed, if it did.
func (a *App) Home() HomeState {
	a.mu.Lock()
	home, client, connection, generation := a.home, a.client, a.state, a.generation
	state := HomeState{Home: home, Root: a.root, Profile: a.profile, Generation: generation, Connection: connection, BoardWindows: a.boardWindows.supported()}
	a.mu.Unlock()
	if client == nil {
		if _, err := resolveHome(home); err != nil {
			state.Error = err.Error()
		} else {
			state.Error = "could not connect to the agent"
		}
	}
	return state
}

// Profiles lists the agents the daemon serves (daemon-wide).
func (a *App) Profiles() (Reply[localapi.ProfileList], error) {
	reply, err := call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.ProfileList, error) { return c.Profiles(ctx) })
	if err == nil {
		a.mu.Lock()
		if reply.Generation == a.generation {
			a.notices.profiles = nil
			for _, p := range reply.Data.Profiles {
				a.notices.profileChanged(p)
			}
		}
		a.mu.Unlock()
	}
	return reply, err
}

// KnownHome is a root or home the launcher offers without a dialog.
type KnownHome struct {
	Path       string `json:"path"`
	Root       bool   `json:"root,omitempty"`
	Remembered bool   `json:"remembered,omitempty"`
}

// KnownHomes lists the remembered choice, $STEAD_ROOT, and ~/.stead when it is
// a host root, else the agent homes ~/.stead/agents/<id>; only directories that
// resolve to a root or home, each once.
func (a *App) KnownHomes() []KnownHome {
	remembered := a.rememberedHome()
	candidates := []string{remembered, os.Getenv("STEAD_ROOT")}
	var last string // the remembered text resolved like each candidate
	if t, err := resolveHome(remembered); err == nil {
		last = t.dir
	}
	if dir, err := os.UserHomeDir(); err == nil {
		stead := filepath.Join(dir, ".stead")
		if exists(filepath.Join(stead, "host.json")) {
			candidates = append(candidates, stead)
		} else {
			configs, _ := filepath.Glob(filepath.Join(stead, "agents", "*", "config.json"))
			for _, config := range configs {
				candidates = append(candidates, filepath.Dir(config))
			}
		}
	}
	known := []KnownHome{}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		t, err := resolveHome(candidate)
		if err != nil || seen[t.dir] {
			continue
		}
		seen[t.dir] = true
		known = append(known, KnownHome{Path: t.dir, Root: t.root, Remembered: t.dir == last})
	}
	return known
}

// AttachHome attaches to one of KnownHomes and remembers it for the next launch.
func (a *App) AttachHome(path string) (HomeState, error) {
	for _, known := range a.KnownHomes() {
		if known.Path == path {
			return a.attachAndRemember(path)
		}
	}
	return a.Home(), pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: path + " is not a known Stead root or home"})
}

// ChooseHome asks the owner for a home directory in a native dialog, opened at
// ~/.stead with hidden files shown, and remembers the choice for the next
// launch. An empty result means cancelled.
func (a *App) ChooseHome() (HomeState, error) {
	options := runtime.OpenDialogOptions{Title: "Stead root or agent home directory", ShowHiddenFiles: true}
	if dir, err := os.UserHomeDir(); err == nil && exists(filepath.Join(dir, ".stead")) {
		options.DefaultDirectory = filepath.Join(dir, ".stead")
	}
	dir, err := chooseDir(a.ctx, options)
	if err != nil || dir == "" {
		return a.Home(), err
	}
	return a.attachAndRemember(dir)
}

// attachAndRemember remembers a valid root or home even while its daemon is
// down: Home().Error tells the page, which shows how to start it.
func (a *App) attachAndRemember(dir string) (HomeState, error) {
	_ = a.attach(dir)
	t, err := resolveHome(dir)
	if err != nil {
		return a.Home(), err
	}
	if err := os.MkdirAll(filepath.Dir(a.configPath), 0700); err != nil {
		return a.Home(), err
	}
	return a.Home(), os.WriteFile(a.configPath, []byte(t.dir+"\n"), 0600)
}

// call runs one client request scoped to profile ("" for daemon-wide calls)
// and turns its error into the JSON the page parses: {code, message, retryable}.
// A response that finishes after another attach is dropped as stale.
func call[T any](a *App, profile string, do func(context.Context, *localclient.Client) (T, error)) (Reply[T], error) {
	return callAtGeneration(a, 0, profile, do)
}

// callAtGeneration runs one client request; when expectedGen > 0, it checks
// expectedGen under the same lock acquisition that captures the client so a
// request from an older window can never hit a newly attached home.
func callAtGeneration[T any](a *App, expectedGen uint64, profile string, do func(context.Context, *localclient.Client) (T, error)) (Reply[T], error) {
	a.mu.Lock()
	client, generation := a.client, a.generation
	a.mu.Unlock()
	if expectedGen > 0 && generation != expectedGen {
		return Reply[T]{}, pageError(&localclient.Error{Code: codeStaleGeneration, Message: "the window reconnected while this request ran"})
	}
	if client == nil {
		return Reply[T]{}, pageError(errors.New("not connected to the agent: choose an Stead root or home directory"))
	}
	if profile != "" {
		client = client.Profile(profile)
	}
	value, err := do(a.ctx, client)
	a.mu.Lock()
	stale := a.generation != generation
	a.mu.Unlock()
	if stale {
		return Reply[T]{}, pageError(&localclient.Error{Code: codeStaleGeneration, Message: "the window reconnected while this request ran"})
	}
	if err != nil {
		return Reply[T]{}, pageError(err)
	}
	return Reply[T]{Generation: generation, ProfileID: profile, Data: value}, nil
}

// pageError keeps the server's code and retry hint; transport failures are
// "unavailable" and retryable, because an admission may or may not have happened.
func pageError(err error) error {
	body := localapi.Error{Code: localapi.CodeUnavailable, Message: err.Error(), Retryable: true}
	var api *localclient.Error
	if errors.As(err, &api) {
		body = localapi.Error{Code: api.Code, Message: api.Message, Retryable: api.Retryable, Accepted: api.Accepted, CommandID: api.CommandID, Details: api.Details}
	}
	data, _ := json.Marshal(body)
	return errors.New(string(data))
}
