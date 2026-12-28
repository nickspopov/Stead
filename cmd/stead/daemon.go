package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// daemonRuntime is the composition owned by one home lock. Its lifetime is the
// process lifetime, independent of which frontend (Slack, local clients) is on.
type daemonRuntime struct {
	command   string
	home      string
	config    config
	owner     *service.Owner
	db        *store.Store
	engine    *engine.Engine
	scheduler *tasks.Service
	processes *processes.Service
	slack     *slack.Service
	host      *host.Host
	hub       *engine.Hub
	claude    *provider.ClaudeCLI
	agy       *provider.Agy
	closers   []closer

	// Host-mode composition (stead host); zero values keep the single-home layout.
	root           string     // the host root; "" in single-home mode
	profile        string     // profile id served by the local API; "" is DefaultProfile
	system         string     // root system prompt; "" is the default profile's prompt
	childSystem    string     // subagent system prompt, set with system
	residentSystem string     // Resident house text, set with system
	authFile       string     // provider logins; "" is providerAuthFile(home)
	signIn         *signIn    // the login of a single home; a host has its own
	slackSlot      *slackSlot // Slack callbacks that follow the host's Slack loop
}

func (d *daemonRuntime) defer_(name string, f func()) {
	d.closers = append(d.closers, closer{name, f})
}

type closer struct {
	name string
	fn   func()
}

// shutdownBound limits each shutdown phase of a single-home process (transport
// return, each Close pass). A part that ignores cancellation must not keep the
// home locked past stead-service's 30 s stop wait; process exit reaps what is
// left. Active runs are cancelled at once and recover as interrupted on the
// next start. A hosted profile is not bounded here: its lock must stay held
// until cleanup really ends, because the host process keeps running.
var shutdownBound = 8 * time.Second

// Close releases in reverse composition order. Outside the host, a closer
// that hangs is abandoned after shutdownBound and the later closers still run
// in one more bounded pass (transport + two passes stay within 30 s).
func (d *daemonRuntime) Close() {
	closers := d.closers
	d.closers = nil
	if d.command == "host" {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i].fn()
		}
		return
	}
	var mu sync.Mutex
	next, pass, current := len(closers)-1, 0, ""
	for attempt := 0; attempt < 2; attempt++ {
		done := make(chan struct{})
		go func(mine int) {
			defer close(done)
			for {
				mu.Lock()
				if pass != mine || next < 0 {
					mu.Unlock()
					return
				}
				c := closers[next]
				next--
				current = c.name
				mu.Unlock()
				c.fn()
			}
		}(attempt)
		select {
		case <-done:
			return
		case <-time.After(shutdownBound):
		}
		mu.Lock()
		pass++ // the stuck pass stops after its closer returns
		fmt.Fprintf(os.Stderr, "shutdown: %s did not close within %s; continuing without it\n", current, shutdownBound)
		remaining := next >= 0
		mu.Unlock()
		if !remaining {
			return
		}
	}
}

// runBounded runs fn until it returns; after ctx ends it waits at most
// shutdownBound and then gives up on fn (its error is then nil).
func runBounded(ctx context.Context, name string, fn func(context.Context) error) error {
	result := make(chan error, 1)
	go func() { result <- fn(ctx) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-result:
		return err
	case <-time.After(shutdownBound):
		fmt.Fprintf(os.Stderr, "shutdown: %s did not stop within %s; continuing without it\n", name, shutdownBound)
		return nil
	}
}

// runtimeCommand runs chat, slack or daemon. slack is daemon with the Slack
// transport enabled; chat keeps the embedded console loop.
func runtimeCommand(command, home string, c config, conversation, text string) error {
	owner, err := service.Acquire(home)
	if errors.Is(err, service.ErrOwned) && command == "chat" {
		return fmt.Errorf("Stead is already running for this agent; write to it in the app or with stead tui (%w)", err)
	}
	if err != nil {
		return err
	}
	defer owner.Close()
	if command != "chat" {
		previous, statusErr := service.ReadStatus(home)
		if statusErr != nil && !errors.Is(statusErr, os.ErrNotExist) {
			return statusErr
		}
		if statusErr == nil && previous.Intent == "stopped" {
			return errors.New("agent is intentionally stopped; use stead-service start explicitly")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d := &daemonRuntime{command: command, home: home, config: c, owner: owner}
	defer d.Close()
	if err = d.compose(ctx); err != nil {
		return err
	}
	if err = d.start(ctx, stop); err != nil {
		return err
	}
	if command == "chat" {
		return chat(ctx, d.engine, conversation, text)
	}
	return d.serve(ctx)
}

func (d *daemonRuntime) compose(ctx context.Context) error {
	c, home := d.config, d.home
	if c.Mode != "" && c.Mode != localapi.ModeHarness {
		return fmt.Errorf("config: mode %q is not supported; the only mode is %q", c.Mode, localapi.ModeHarness)
	}
	system, childSystem, residentSystem, authFile := d.system, d.childSystem, d.residentSystem, d.authFile
	if system == "" {
		name, command := profileName(localapi.DefaultProfile, c.Name), slackCommand(localapi.DefaultProfile, c)
		system = systemPrompt(name, command, d.command == "slack", false)
		childSystem = systemPrompt(name, command, d.command == "slack", true)
		residentSystem = residentSystemPrompt(name, command, d.command == "slack")
	}
	// The root is Stead's own data also for an agent of it that runs without stead host.
	root := d.root
	if hosting, hosted := hostedRoot(home); hosted {
		root = hosting
	}
	if authFile == "" {
		var err error
		base := home
		if root != "" {
			base = root // stead auth login saves there for every agent of the root
		}
		if authFile, err = providerAuthFile(base); err != nil {
			return err
		}
	}
	skillPaths := c.SkillPaths
	var kernelEnv []string
	if d.root != "" {
		// stead host: the root's skills are shared and read-only to profiles; an
		// unqualified stead CLI in this profile's kernels and shells targets its home.
		skillPaths = append([]string{filepath.Join(d.root, "skills")}, c.SkillPaths...)
		kernelEnv = []string{"STEAD_HOME=" + home, "STEAD_ROOT=" + d.root}
	}
	if c.CacheRetention != "" && !engine.ValidCacheRetention(c.CacheRetention) {
		return errors.New("config: cacheRetention must be none, short or long")
	}
	for name, sizes := range map[string]map[string]int{"contextWindows": c.ContextWindows, "contextMax": c.ContextMax} {
		for key, window := range sizes {
			if provider, model, ok := strings.Cut(key, "/"); !ok || provider == "" || model == "" || window <= 0 {
				return fmt.Errorf("config: %s %q must map provider/model to a positive token count", name, key)
			}
		}
	}
	if c.ContextTailTokens < 0 {
		return errors.New("config: contextTailTokens must not be negative")
	}
	if err := engine.ValidateShellEnv(c.ShellEnv); err != nil {
		return err
	}
	bridgeEnv := providerEnvironment()
	bridgeEnv = append(bridgeEnv, "STEAD_AUTH_LOCK_PYTHON="+c.Python)
	bridge, claude, err := providers(c, authFile, bridgeEnv)
	if err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		return err
	}
	d.db = db
	d.defer_("state store", func() { db.Close() })
	if err = d.owner.WriteStatus(service.Status{Mode: d.command, State: "starting", Intent: "running"}); err != nil {
		return err
	}
	if _, err = db.RecoverInterrupted(ctx); err != nil {
		return err
	}
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		return err
	}
	if err = mem.Init(ctx); err != nil {
		return err
	}
	requestDumps := filepath.Join(home, "requests")
	if err = os.MkdirAll(requestDumps, 0o700); err != nil {
		return err
	}
	if err = provider.PruneRequestDumps(requestDumps, 7*24*time.Hour); err != nil {
		return err
	}
	bridge.Bridge.DumpDir = requestDumps
	claude.Home, claude.Sessions = filepath.Join(home, "cli", provider.ClaudeCLIProvider), db
	bridge.Agy.Home, bridge.Agy.Sessions = filepath.Join(home, "cli", provider.AgyProvider), db
	d.claude = claude
	d.defer_("Claude CLI provider", claude.Close)
	if d.root == "" {
		d.signIn = newSignIn(c.Node, c.Python, c.Repository, authFile)
		d.defer_("sign-in", d.signIn.Close)
		context.AfterFunc(ctx, d.signIn.cancel) // the other parts close first and can take long
	}
	d.agy = bridge.Agy
	d.defer_("agy provider", bridge.Agy.Close)
	workerPython, err := skillPython(home, c.Python)
	if err != nil {
		return err
	}
	artifactDir := filepath.Join(home, "artifacts")
	runtime := &engine.Engine{Memory: mem, Store: db, Provider: bridge, ResolveModel: bridge.ResolveModel, ValidateModel: bridge.ValidateAuthorization, Config: engine.Config{BoardHome: home, SteadDirs: []string{root, defaultRoot()}, Python: workerPython, KernelScript: filepath.Join(c.Repository, "python/stead_repl.py"), Provider: c.Provider, Model: c.Model, Thinking: c.Thinking, CacheRetention: c.CacheRetention, System: system, ChildSystem: childSystem, ResidentSystem: residentSystem, SlackConfigured: d.command == "slack" || d.slackSlot != nil, MemoryPrompt: memoryPrompt, MaxSteps: maxSteps(c.MaxSteps), MaxKernels: c.MaxKernels, KernelIdleTimeout: time.Duration(c.KernelIdleSeconds) * time.Second, KernelEnv: kernelEnv, RequestDumps: requestDumps, ContextTailTokens: c.ContextTailTokens, VoiceName: d.voiceName(), ShellEnv: c.ShellEnv}}
	runtime.PersistDefault = func(provider, model, thinking string) error {
		return saveModelDefault(home, provider, model, thinking)
	}
	runtime.OfferedTools, runtime.OfferedConnectors = claude.OfferedTools, claude.OfferedConnectors
	runtime.PersistContextSize = func(key string, maximum int) error { return saveContextSize(home, key, maximum) }
	d.engine = runtime
	d.defer_("engine", func() { runtime.Close() })
	d.hub = engine.NewHub()
	runtime.Observer = d.hub
	skillManager, err := skills.New(skills.Config{AgentHome: home, ProjectPaths: c.ProjectSkillPaths, ConfigPaths: skillPaths})
	if err != nil {
		return err
	}
	runtime.Skills = skillManager
	mcpManager := mcp.New(home)
	d.defer_("MCP", func() { mcpManager.Close() })
	runtime.MCP = mcpManager

	catalog, err := bridge.Models(ctx)
	if err != nil {
		return fmt.Errorf("model catalog: %w", err)
	}
	runtime.ContextSizes = provider.NewContextSizes(c.ContextWindows, c.ContextMax, catalog, bridge.Bridge.ContextSizes)
	// claude-cli windows change once the CLI reports them, so they are read live.
	runtime.Models = slices.DeleteFunc(catalog, func(m provider.Model) bool { return m.Provider == provider.ClaudeCLIProvider })
	runtime.LoadedModels = func() []provider.Model { return append(claude.Models(), bridge.Agy.Models()...) }
	runtime.PrepareModel = bridge.PrepareModel
	bridge.Agy.SweepStale()
	if err = runtime.ConfigureSessions(); err != nil {
		return err
	}
	if err = runtime.ConfigureHarness(); err != nil {
		return err
	}
	if err = runtime.ConfigureContext(); err != nil {
		return err
	}
	h := &host.Host{Home: home, ArtifactDir: artifactDir, Engine: runtime, Store: db, Memory: mem}
	d.host = h
	d.defer_("host", func() { h.Close() })
	taskConfig := tasks.Config{Path: filepath.Join(home, "tasks.sqlite"), Workers: c.TaskWorkers, CoordinationWorkers: c.CoordinationWorkers, MaxDepth: c.MaxAgentDepth, MaxAgents: c.MaxAgents, MaxPendingMessages: c.MaxPendingMessages, MessageRateLimit: c.MessageRateLimit, Engine: runtime, ResidentEpoch: runtime.ResidentEpochAt, RootPeers: runtime.RootSessionPeers, ListRootPeers: runtime.ListRootSessionPeers, DeleteConversation: runtime.DeleteAgentConversation}
	if d.command == "chat" {
		// The console is chat's transport: legacy destinations print here.
		taskConfig.Deliver = consoleDelivery()
	} else {
		taskConfig.ResolveDestination = h.ResolveDestination
		taskConfig.Deliver = h.Deliver
		taskConfig.JobOccurred = h.JobOccurred
		taskConfig.ChildStopped = h.ChildStopped
		runtime.SendFile = h.SendFile
		runtime.Slack = h.Slack
		runtime.ResidentSend = d.sendResidentAction
		runtime.SlackThread = h.SlackThread
		runtime.Config.ArtifactDirectory = artifactDir
	}
	scheduler, err := tasks.Open(taskConfig)
	if err != nil {
		return err
	}
	d.scheduler = scheduler
	runtime.Tasks = scheduler
	h.Tasks = scheduler
	d.defer_("task store", func() { scheduler.Close() })

	if err = runtime.RecoverResident(ctx); err != nil {
		return err
	}
	if err = runtime.RecoverContinual(ctx); err != nil {
		return err
	}
	processReady := make(chan struct{})
	processService, err := processes.Open(processes.Config{Root: filepath.Join(home, "processes"), Notify: func(eventCtx context.Context, event processes.Event) error {
		select {
		case <-processReady:
			return runtime.NotifyProcess(eventCtx, event)
		case <-eventCtx.Done():
			return eventCtx.Err()
		}
	}})
	if err != nil {
		return err
	}
	d.processes = processService
	runtime.Processes = processService
	h.Processes = processService
	close(processReady)
	d.defer_("shells", func() { processService.Close() })

	if d.command == "slack" {
		if c.OwnerUserID == "" || c.WorkspaceID == "" {
			return errors.New("Slack ownerUserId/workspaceId not configured")
		}
		apiURL, err := slackAPIURL()
		if err != nil {
			return err
		}
		slackService, err := slack.New(slack.Config{BotToken: os.Getenv("SLACK_BOT_TOKEN"), AppToken: os.Getenv("SLACK_APP_TOKEN"), OwnerUserID: c.OwnerUserID, WorkspaceID: c.WorkspaceID, PeerUserIDs: c.SlackPeerUserIDs, DBPath: filepath.Join(home, "slack.sqlite"), ArtifactDir: artifactDir, APIURL: apiURL,
			Command: slackCommand(localapi.DefaultProfile, c), ChannelMentionOnly: slackChannelMentionOnly(localapi.DefaultProfile, c)}, runtime)
		if err != nil {
			return err
		}
		d.slack = slackService
		d.defer_("Slack", func() { slackService.Close() })
		h.SlackDeliver = slackService.Enqueue
		h.SlackFile = slackService.SendConversationFile
		h.SlackStop = slackService.Stop
		h.SlackCall = slackService.Call
	}
	if d.slackSlot != nil {
		h.SlackDeliver = d.slackSlot.deliver
		h.SlackFile = d.slackSlot.sendFile
		h.SlackStop = d.slackSlot.stop
		h.SlackCall = d.slackSlot.call
	}
	return nil
}

func consoleDelivery() func(context.Context, tasks.Delivery) error {
	var mu sync.Mutex
	return func(_ context.Context, d tasks.Delivery) error {
		mu.Lock()
		defer mu.Unlock()
		if d.Error != "" {
			_, err := fmt.Fprintln(os.Stderr, "Background task failed:", d.Error)
			return err
		}
		_, err := fmt.Fprintln(os.Stdout, d.Text)
		return err
	}
}

// start opens owner controls and starts the scheduler and kernel maintenance.
func (d *daemonRuntime) start(ctx context.Context, stop func()) error {
	controls := service.Controls{Stop: stop, Restart: stop, Status: func(statusCtx context.Context) (any, error) {
		if d.slack != nil {
			status, err := d.slack.Status(statusCtx)
			return struct {
				slack.Status
				ClaudeCLI []provider.ClaudeCLIParked `json:"claudeCLI"`
			}{status, d.claude.Parked()}, err
		}
		return map[string]any{"mode": d.command, "claudeCLI": d.claude.Parked()}, nil
	}}
	if d.command != "chat" {
		apiConfig, err := d.apiConfig(func() string { return d.owner.CurrentStatus().State })
		if err != nil {
			return err
		}
		api, err := apiserver.NewHandler(apiConfig)
		if err != nil {
			return err
		}
		controls.API, controls.ConnContext = api, localapi.ConnContext
		if web := d.config.Web; web != nil && web.Listen != "" {
			gatewayAPI, err := apiserver.NewGatewayHandler(apiConfig)
			if err != nil {
				return err
			}
			if err := d.serveWeb(*web, gatewayAPI); err != nil {
				return err
			}
		}
	}
	if err := d.owner.StartControl(ctx, controls); err != nil {
		return err
	}
	return d.startWork(ctx)
}

func (d *daemonRuntime) apiConfig(state func() string) (apiserver.Config, error) {
	var instance [8]byte
	if _, err := rand.Read(instance[:]); err != nil {
		return apiserver.Config{}, err
	}
	root, profile := d.root, d.profile
	if root == "" {
		root, profile = d.home, localapi.DefaultProfile
	}
	config := apiserver.Config{
		Host: d.host, Hub: d.hub, ChatReceipts: d.host.ChatReceipts, Instance: hex.EncodeToString(instance[:]),
		SlackEnabled: d.slack != nil || d.slackSlot != nil, State: state, ProfileID: profile,
		VoiceRoot: root,
	}
	if d.signIn != nil {
		config.SignIn = d.signIn
	}
	return config, nil
}

// voiceName is the agent's name in the instructions of its voice calls.
func (d *daemonRuntime) voiceName() string {
	if d.root == "" {
		return profileName(localapi.DefaultProfile, d.config.Name)
	}
	return profileName(d.profile, d.config.Name)
}

// startWork starts the scheduler and kernel maintenance.
func (d *daemonRuntime) startWork(ctx context.Context) error {
	if err := d.scheduler.Start(ctx); err != nil {
		return err
	}
	d.defer_("task scheduler (active runs)", func() { d.scheduler.Stop(context.Background()) })
	if err := d.host.ResumeCompactions(ctx); err != nil {
		return err
	}
	d.background(ctx, func(ctx context.Context) {
		// A failure keeps the sizes known so far; an opened model picker asks again.
		for {
			_ = d.engine.ContextSizes.Refresh(ctx, 0)
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	})
	if d.command != "chat" {
		d.background(ctx, func(ctx context.Context) {
			watchMemoryRemote(ctx, d.home, d.host.Memory, d.host.Memory.PushPrivateGitHub, 30*time.Second)
		})
	}
	d.every(ctx, host.ReminderPoll, func(tickCtx context.Context) {
		if err := d.host.CheckReminders(tickCtx, time.Now()); err != nil && tickCtx.Err() == nil {
			fmt.Fprintln(os.Stderr, "Reminders check failed:", err)
		}
	})
	d.every(ctx, time.Minute, func(tickCtx context.Context) {
		if err := d.engine.PrewarmResident(tickCtx); err != nil && tickCtx.Err() == nil {
			fmt.Fprintln(os.Stderr, "Resident cache maintenance paused; see the Resident board.")
		}
	})
	d.every(ctx, time.Minute, func(tickCtx context.Context) {
		if _, err := d.engine.EvictIdleKernels(tickCtx); err != nil {
			fmt.Fprintln(os.Stderr, "Kernel maintenance failed:", err)
		}
		d.claude.EvictIdle()
		d.agy.EvictIdle()
		for _, removeDeleted := range []func(context.Context) error{d.claude.RemoveDeleted, d.agy.RemoveDeleted} {
			if err := removeDeleted(tickCtx); err != nil {
				fmt.Fprintln(os.Stderr, "CLI session cleanup failed:", err)
			}
		}
	})
	return nil
}

// every runs fn on a ticker until ctx ends; Close waits for it.
func (d *daemonRuntime) every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	d.background(ctx, func(tickCtx context.Context) {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case <-ticker.C:
				fn(tickCtx)
			}
		}
	})
}

// background runs fn, which returns when its context ends; Close waits for it.
func (d *daemonRuntime) background(ctx context.Context, fn func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	d.defer_("periodic maintenance", func() { cancel(); <-done })
	go func() {
		defer close(done)
		fn(ctx)
	}()
}

// serve runs until stop/restart or a Slack transport failure.
func (d *daemonRuntime) serve(ctx context.Context) error {
	if err := d.owner.WriteStatus(service.Status{Mode: d.command, State: "running"}); err != nil {
		return err
	}
	var runErr error
	if d.slack != nil {
		runErr = runBounded(ctx, "Slack transport", d.slack.Run)
	} else {
		<-ctx.Done()
	}
	if ctx.Err() != nil {
		state, err := service.ReadStatus(d.home)
		if err != nil {
			return err
		}
		if state.Intent == "stopped" {
			return nil
		}
		return errors.New("service restart requested")
	}
	return runErr
}

func chat(ctx context.Context, runtime *engine.Engine, conversation, text string) error {
	var err error
	if conversation == "" {
		conversation, err = runtime.StartConversation(ctx)
		if err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr, "Conversation:", conversation)
	noGoal := func(text string) error {
		if _, _, goal := localclient.ParseGoal(text); goal {
			return errors.New("/goal does not work in this chat, and nothing was sent; use stead ask \"/goal ...\", the TUI or the app")
		}
		return nil
	}
	if text != "" {
		if err := noGoal(text); err != nil {
			return err
		}
		answer, err := runtime.Respond(ctx, conversation, text)
		if err != nil {
			return err
		}
		fmt.Println(answer)
		return nil
	}
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 4096), 1<<20)
	for {
		fmt.Print("> ")
		if !input.Scan() {
			return input.Err()
		}
		if input.Text() == "/exit" {
			return nil
		}
		if err := noGoal(input.Text()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			continue
		}
		answer, err := runtime.Respond(ctx, conversation, input.Text())
		if err != nil {
			fmt.Fprintln(os.Stderr, "Request failed:", err)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		fmt.Println(answer)
	}
}

// sendResidentAction targets the admitted inbox row, never a conversation's
// canonical route. Hosted profiles may reconnect with a new transport.
func (d *daemonRuntime) sendResidentAction(ctx context.Context, action store.ResidentAction, epoch int64) (string, error) {
	svc := d.slack
	if d.slackSlot != nil {
		svc = d.slackSlot.current()
	}
	if svc == nil {
		return "not_queued", host.ErrTransportDisabled
	}
	target := slack.ResidentTarget{InputKey: action.InputKey, Conversation: action.ConversationID, Epoch: epoch}
	switch action.Kind {
	case "message":
		return svc.ResidentReply(ctx, action.ID, target, action.Text)
	case "reaction":
		return svc.ResidentReact(ctx, action.ID, target, action.Text)
	default:
		return "not_queued", errors.New("unsupported Resident action")
	}
}
