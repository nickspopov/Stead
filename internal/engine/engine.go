package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type Config struct {
	SteadDirs []string // directories with Stead's own data besides BoardHome, never granted to a board
	BoardHome string   // agent home for board projects, shared data sources and oversized host results (spill/)
	// ArtifactDirectory is the transport-configured absolute staging directory, not an agent cwd.
	ArtifactDirectory                                                         string
	Python, KernelScript, Provider, Model, System, Thinking, WorkingDirectory string
	MaxSteps                                                                  int
	MaxKernels                                                                int
	KernelIdleTimeout                                                         time.Duration
	// CacheRetention is the home default prompt-cache retention; empty means long.
	CacheRetention string
	// NativeTools are the claude CLI's own tools this conversation may use (SetNativeTools).
	NativeTools []string
	// ChildSystem replaces System for subagent conversations.
	ChildSystem string
	// ResidentSystem replaces System for the Resident root.
	ResidentSystem  string
	SlackConfigured bool
	// MemoryPrompt is the memory-rules section of System and ChildSystem, omitted for memory "none" children.
	MemoryPrompt string
	// KernelEnv (KEY=value) is added to every kernel's environment and so to its shells.
	KernelEnv []string
	// RequestDumps is the provider bridge's DumpDir, read by context.dump; empty means no dumps.
	RequestDumps string
	// ContextTailTokens is the verbatim tail kept after compaction; 0 is the context default.
	ContextTailTokens int
	// VoiceName is the agent's name in the instructions of its voice calls.
	VoiceName string
	// ContextWindow replaces the catalog window of the selected model; 0 keeps
	// it. modelConfig sets it, so a run keeps the size it was admitted with.
	ContextWindow int
	// ShellEnv adds default environment variables to this profile's Python
	// kernels and managed shells; explicit env passed to shell.start overrides it.
	ShellEnv map[string]string
}
type Engine struct {
	Context       *contextmanager.Manager
	Tasks         *tasks.Service
	Processes     *processes.Service
	Skills        *skills.Manager
	MCP           *mcp.Manager
	Harness       *harness.Service
	Sessions      *sessions.Service
	Memory        *memory.Memory
	Store         *store.Store
	Provider      provider.Client
	ResolveModel  func(context.Context, string) (string, string, error)
	ValidateModel func(context.Context, string, string, string) error
	// OfferedTools and OfferedConnectors list what SetNativeTools can name; nil without the claude CLI.
	OfferedTools      func(context.Context) ([]string, error)
	OfferedConnectors func(context.Context) ([]provider.NativeConnector, error)
	Models            []provider.Model
	SendFile          func(context.Context, string, string, string) (*LocalFile, error)
	Slack             func(ctx context.Context, conversation, method string, args json.RawMessage) (json.RawMessage, error)
	// ResidentSend hands a newly recorded Slack action of the Resident at epoch
	// to the transport and returns its state: queued, rejected, not_queued or
	// unknown. It is never called for a repeated action ID.
	ResidentSend func(ctx context.Context, action store.ResidentAction, epoch int64) (string, error)
	// SlackThread reports whether stored routing binds conversation to a Slack
	// thread, so host deliveries go there; nil means never.
	SlackThread func(ctx context.Context, conversation string) (bool, error)
	Observer    Observer
	Config      Config
	// PersistDefault saves a new home default selection (config.json).
	PersistDefault func(provider, model, thinking string) error
	// LoadedModels, when set, returns models a provider loads after startup (agy, on first use).
	LoadedModels func() []provider.Model
	// ContextSizes holds the sizes that differ from the catalog's; nil means none.
	ContextSizes *provider.ContextSizes
	// PersistContextSize saves a choice for a "provider/model" (config.json):
	// the maximum in tokens, or 0 for the standard size.
	PersistContextSize func(key string, maximum int) error
	// PrepareModel, when set, loads such a model's catalog entry before its context is sized.
	PrepareModel func(ctx context.Context, provider, model string) error
	// defaultMu guards Config.Provider, Model and Thinking; see defaultConfig.
	modelWaits          sync.Map // running IDs awaiting first model output beyond the warning threshold
	defaultMu           sync.RWMutex
	mu                  sync.Mutex
	kernelMu            sync.Mutex
	reflectMu           sync.Mutex // the home's single reflection run, reflection.go
	boardMu             sync.Mutex
	boardData           boardDataRuntime
	compactMu           sync.Mutex             // compaction request state, compaction.go
	boardFileRates      map[string]boardRate   // file calls per board, board_files.go
	boardFileTurn       chan struct{}          // held by the one file change being made, board_files.go
	boardFileChange     *boardFileChange       // that change once it is admitted
	boardActed          map[string][]time.Time // accepted board actions per board in the last minute, board.go
	closed              bool
	sessions            map[string]*session
	warm                *residentWarm // last eligible Resident request; guarded by mu, never persisted
	defaultSelectionGen uint64        // bumped on SetDefaultModel changes; guarded by mu
	residentControl     residentControl
	residentStopMu      sync.Mutex // excludes schedule admission and competing routing backups during BeginResidentStop
	residentChangedMu   sync.Mutex // order the state read and publication of resident.changed
	memoryEventsMu      sync.Mutex // the Resident's memory cursor and its rows, resident_memory_events.go
	memorySeen          memorySeen // what each conversation last read or wrote, memory_change.go
	// residentVoice holds the cancel funcs of in-flight Resident voice session
	// requests by conversation; guarded by residentStopMu.
	residentVoice map[string]map[*int]context.CancelFunc
	// goalMu keeps the check whether a goal may be set together with setting
	// it, or with admitting the message that will (goals.go).
	goalMu sync.Mutex
	// stopping fences new run admission during StopConversation; see local_input.go.
	stopping map[string]int
}
type session struct {
	lastUsed time.Time
	eventMu  sync.Mutex
	stopMu   sync.Mutex // host stop including its receipt, before eventMu
	gate     chan struct{}
	kernel   *kernel.Kernel
	// restored is the checkpoint loaded into the current kernel until the next tool result reports it.
	restored *kernel.Checkpoint
	cancel   context.CancelFunc
	// prep marks preemptible maintenance as the gate holder; waiting
	// counts foreground callers blocked on the gate. Both are guarded by e.mu.
	prep       bool
	waiting    int
	warmReason string // current maintenance pause, guarded by e.mu
	// warmHit is when a prewarm last found the whole prefix cached, guarded by e.mu.
	warmHit time.Time
	// selectionGen is bumped on committed SetConversationModel calls, guarded by e.mu.
	selectionGen uint64
}

func (e *Engine) get(id string) *session {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sessions == nil {
		e.sessions = make(map[string]*session)
	}
	s := e.sessions[id]
	if s == nil {
		s = &session{gate: make(chan struct{}, 1)}
		e.sessions[id] = s
	}
	return s
}
func (e *Engine) StartConversation(ctx context.Context) (string, error) {
	return e.Store.CreateConversation(ctx)
}
func (e *Engine) Cancel(id string) error {
	s := e.get(id)
	e.mu.Lock()
	e.dropWarmLocked(id)
	if s.cancel != nil {
		s.cancel()
	}
	e.mu.Unlock()
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	var cancelErr error
	if e.Store != nil {
		// FinishResidentStop publishes Off under eventMu, so this check cannot
		// be overtaken by a Stop queued behind it.
		if err := e.refuseResidentOff(context.Background(), id); err != nil {
			return err
		}
		cancelErr = e.advanceProcessGeneration(context.Background(), id)
	}
	if e.Tasks != nil {
		cancelErr = errors.Join(cancelErr, e.Tasks.CancelConversation(context.Background(), id))
	}
	cancelErr = errors.Join(cancelErr, e.SuspendGoal(context.Background(), id, suspendedByStop))
	if e.Processes != nil {
		cancelErr = errors.Join(cancelErr, e.Processes.CancelOwner(context.Background(), id))
	}
	return cancelErr
}
func (e *Engine) Respond(ctx context.Context, id, text string) (string, error) {
	return e.respond(ctx, id, text, nil, nil, "")
}
func (e *Engine) respond(ctx context.Context, id, text string, images, files json.RawMessage, inputKey string) (string, error) {
	return e.respondSteered(ctx, id, text, images, files, inputKey, nil)
}

// Steering is polled only outside an admitted tool batch. The final poll also
// closes intake so arrivals after that boundary belong to the next turn.
func (e *Engine) respondSteered(ctx context.Context, id, text string, images, files json.RawMessage, inputKey string, next func(context.Context, string, bool) (bool, error)) (string, error) {
	answer, _, err := e.respondAdmitted(ctx, id, text, images, files, inputKey, next, false)
	return answer, err
}
func (e *Engine) TryRespondInput(ctx context.Context, id, inputKey, text string) (string, bool, error) {
	return e.respondAdmitted(ctx, id, text, nil, nil, inputKey, nil, true)
}
func (e *Engine) respondAdmitted(ctx context.Context, id, text string, images, files json.RawMessage, inputKey string, next func(context.Context, string, bool) (bool, error), try bool) (answer string, started bool, err error) {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return "", false, errors.New("engine is closed")
	}
	s := e.get(id)
	if try {
		e.preemptPreparation(s)
		select {
		case s.gate <- struct{}{}:
			started = true
		default:
			return "", false, nil
		}
	} else {
		if err := e.awaitGate(ctx, s); err != nil {
			return "", false, err
		}
		started = true
	}
	// prepare starts background preparation that took over the gate.
	var prepare func()
	defer func() {
		e.TouchKernel(id)
		if prepare == nil {
			<-s.gate
		} else {
			prepare()
		}
	}()
	e.mu.Lock()
	startConvGen, startDefGen := s.selectionGen, e.defaultSelectionGen
	e.mu.Unlock()
	ctx = e.pinDefault(ctx, id)
	config, inherited, err := e.modelConfigWithSource(ctx, id)
	if err != nil {
		return "", started, err
	}
	ctx = context.WithValue(ctx, runConfigKey{}, runConfig{id, config})
	ctx = context.WithValue(ctx, memoryConversationKey{}, id)
	ctx = pinProjectInstructions(ctx, config.WorkingDirectory)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return "", started, errors.New("engine is closed")
	}
	if e.stopping[id] > 0 {
		e.mu.Unlock()
		if try {
			return "", false, nil
		}
		return "", started, ErrStopping
	}
	e.dropWarmLocked(id)
	s.cancel = cancel
	e.mu.Unlock()
	// prepared is the state of a completed Resident run. The run's cancellation
	// stays registered until the hand-off decision, so a Stop is never missed.
	var prepared *store.ResidentState
	var candidate *residentWarm
	defer func() {
		e.mu.Lock()
		s.cancel = nil
		if prepared != nil {
			prepare = e.handOffLocked(ctx, id, s, prepared.Epoch, config)
			if prepare != nil && candidate != nil &&
				s.selectionGen == startConvGen && (!inherited || e.defaultSelectionGen == startDefGen) {
				candidate.inherited = inherited
				e.warm = candidate
				s.warmReason = ""
			}
		}
		e.mu.Unlock()
		if prepared != nil {
			// A commit during the final step found the run busy; tell it now.
			e.noteMemoryChange(context.WithoutCancel(ctx))
		}
	}()
	incomingEpoch := input.ResidentEpoch(ctx)
	if admissionErr := e.RequireSessionAdmission(ctx, id); admissionErr != nil {
		if incomingEpoch != 0 && errors.Is(admissionErr, ErrResidentOff) {
			return "", started, input.ErrResidentFenced
		}
		return "", started, admissionErr
	}
	// resident is the admitted Resident state, nil for every other conversation.
	var resident *store.ResidentState
	if state, residentErr := e.Store.Resident(ctx, id); residentErr == nil {
		if incomingEpoch != 0 && (state.Mode != store.ResidentOn || incomingEpoch != state.Epoch) {
			return "", started, input.ErrResidentFenced
		}
		if state.Mode != store.ResidentOn {
			return "", started, ErrResidentOff
		}
		if e.Context == nil {
			return "", started, errors.New("the Resident needs Stead's context manager")
		}
		resident = &state
	} else if !errors.Is(residentErr, store.ErrNotFound) {
		return "", started, residentErr
	} else if incomingEpoch != 0 {
		return "", started, input.ErrResidentFenced
	}
	if err = e.reconcileTools(ctx, id); err != nil {
		return "", started, err
	}
	source, err := e.inputSource(ctx, inputKey)
	if err != nil {
		return "", started, err
	}
	hostAt, _ := ctx.Value(hostTextKey{}).(int)
	if images == nil && files == nil {
		var appended int
		if text, images, files, appended, err = e.inputAttachments(ctx, id, inputKey, input.Neutralize(text)); err != nil {
			return "", started, err
		}
		hostAt = max(hostAt, appended)
	}
	if source.Kind == "owner" {
		// Owner text is stored unchanged below, so the offset holds.
		source.HostTextAt = hostAt
	}
	facts, err := e.routeFacts(ctx, id)
	if err != nil {
		return "", started, err
	}
	facts.resident = resident != nil
	route, err := e.runRoute(ctx, id, inputKey, facts)
	if err != nil {
		return "", started, err
	}
	if text, err = e.withEventNote(ctx, text, route, source); err != nil {
		return "", started, err
	}
	message := store.Message{Role: "user", Text: text, Images: images, Files: files, Source: source}
	var run string
	var inputID int64
	err = e.storeInput(ctx, id, inputKey, message, func(m store.Message) (err error) {
		if resident != nil {
			run, inputID, err = e.Store.StartResidentRunMessage(ctx, id, m, inputKey, resident.Epoch, resident.Settings.AutoReply)
		} else {
			run, inputID, err = e.Store.StartRunMessage(ctx, id, m, inputKey)
		}
		return err
	})
	if errors.Is(err, errResumeObsolete) {
		return "", started, nil // nothing to answer: no run, no row
	}
	if resident != nil {
		if errors.Is(err, store.ErrResidentNotOn) {
			if incomingEpoch != 0 {
				return "", started, input.ErrResidentFenced
			}
			return "", started, ErrResidentOff
		}
	}
	if err != nil {
		return "", started, err
	}
	e.observeMessages(id, run, []store.Message{{ID: inputID, Role: "user"}})
	e.observeRun(ctx, EventRunStarted, id, run, "running", "")
	onWait := func(delayed bool) {
		if delayed {
			e.modelWaits.Store(run, true)
		} else {
			e.modelWaits.Delete(run)
		}
		e.observe(Event{Kind: EventSnapshotInvalidate, ConversationID: id, Sections: []string{"conversations"}})
	}
	ctx = provider.WithModelWait(ctx, onWait)
	finished := false
	// failure is the store Failure label of the phase whose error ends the run.
	failure := ""
	defer func() {
		if !finished {
			if settleErr := e.settleGoalUsage(context.WithoutCancel(ctx), id); settleErr != nil {
				err = errors.Join(err, settleErr)
			}
			status := "failed"
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, ErrResidentOff) {
				status = "cancelled"
			}
			var finishErr error
			if status == "failed" {
				f := newRunFailure(ctx, failure, err)
				err = f
				finishErr = e.Store.FailRun(context.WithoutCancel(ctx), run, f.label)
			} else {
				finishErr = e.Store.FinishRun(context.WithoutCancel(ctx), run, status, nil)
			}
			if finishErr != nil {
				err = errors.Join(err, finishErr)
			} else {
				notice := ""
				if status == "failed" && !facts.child && e.Observer != nil {
					notice = e.failureNotice(context.WithoutCancel(ctx), run)
				}
				e.observeRun(ctx, EventRunFinished, id, run, status, notice)
			}
		}
	}()
	steps := config.MaxSteps
	if steps == 0 {
		steps = 200
	}
	textContinuations := 0
	countedGoal := "" // the goal this run is counted as a turn of
	lastText := ""
	var toolStarted time.Time
	toolDetail := ""
	defer func() {
		if !toolStarted.IsZero() {
			e.recordRunEvent(ctx, run, id, "tool", toolDetail, toolStarted, runEventStatus(err))
		}
	}()
	// The base prompt is pinned for the run so its requests share one cacheable prefix.
	var runSystem string
	if resident != nil {
		runSystem, err = e.residentPrompt(ctx, id, config, resident.Settings)
	} else {
		runSystem, err = e.basePrompt(ctx, id, config)
	}
	if err != nil {
		return "", started, err
	}
	notes := stepNotes{goal: map[int64]string{}, context: map[int64]string{}}
	// A provider context overflow is retried once per run after compaction;
	// overflowErr keeps it until a step built after it commits, so a Resident
	// steered off the retry's answer folds again and a failure reports it.
	var overflowErr error
	var rejectedTokens int
	overflowRetried := false
	// memoryPinned is set once the first step decided whether to rebase the
	// Resident's memory snapshot.
	memoryPinned := false
	nativeRequested := false // the last response has native calls to allow
	for step := 0; step < steps; step++ {
		if err = ctx.Err(); err != nil {
			return "", started, err
		}
		if resident != nil {
			if err = e.RequireResidentEpoch(ctx, id, resident.Epoch); err != nil {
				return "", started, err
			}
		}
		if _, err = e.taskSteering(ctx, id, run, inputKey, facts, &route); err != nil {
			return "", started, err
		}
		if next != nil {
			if _, err = next(ctx, run, false); err != nil {
				return "", started, err
			}
		}
		if resident != nil && e.Memory != nil {
			var start *memoryStart
			if !memoryPinned {
				start = &memoryStart{prefix: memoryPrefix(config, runSystem)}
				if start.cold, err = e.residentCacheCold(ctx, id, config, time.Now()); err != nil {
					return "", started, err
				}
			}
			if err = e.reconcileMemory(ctx, id, run, start); err != nil {
				return "", started, err
			}
			memoryPinned = true
		}
		hostStarted := time.Now()
		var history []store.Message
		if e.Context == nil {
			var readErr error
			if history, readErr = e.Store.Messages(ctx, id); readErr != nil {
				return "", started, readErr
			}
		}
		var skillSnapshot skills.Catalog
		if e.Skills != nil {
			var skillErr error
			skillSnapshot, skillErr = e.projectSkills(config).Discover()
			if skillErr != nil {
				return "", started, skillErr
			}
		}
		system := runSystem
		var routingAccept map[string]json.RawMessage
		if resident != nil {
			var note string
			note, routingAccept, err = e.ResidentRoutingNote(ctx, id, resident.Epoch)
			if err != nil {
				return "", started, err
			}
			if note != "" {
				system += "\n\n# Slack routing backup\n" + note
			}
		}
		e.recordRunEvent(ctx, run, id, "host", "prompt", hostStarted, "ok")
		if resident == nil {
			compactStarted := time.Now()
			compactNotice, compactErr := e.applyPendingCompaction(ctx, id, system)
			if compactErr != nil {
				failure = contextFailure(compactErr, store.FailureContextCompaction)
				return "", started, compactErr
			}
			e.recordRunEvent(ctx, run, id, "host", "compaction-check", compactStarted, "ok")
			system += compactNotice
		}
		memoryRevision := ""
		baseSystem := system
		var notice contextmanager.Assembly
		if e.Context != nil {
			buildContext := func() (contextmanager.Assembly, error) {
				buildStarted := time.Now()
				var a contextmanager.Assembly
				var err error
				switch {
				case resident == nil:
					a, err = e.Context.Build(ctx, id, baseSystem)
				case overflowErr != nil:
					a, err = e.Context.BuildOverflowStep(ctx, id, baseSystem, resident.Settings, rejectedTokens)
				default:
					a, err = e.Context.BuildStep(ctx, id, baseSystem, resident.Settings)
				}
				e.recordRunEvent(ctx, run, id, "host", "context-build", buildStarted, runEventStatus(err))
				return a, err
			}
			assembly, buildErr := buildContext()
			if buildErr == nil && resident != nil && e.Memory != nil {
				for attempt := 0; ; attempt++ {
					rebuild, memErr := e.reconcileBuiltMemory(ctx, id, run, resident.Epoch, assembly, attempt < maxResidentMemoryRebuilds)
					if memErr != nil {
						buildErr = memErr
						break
					}
					if !rebuild {
						break
					}
					if attempt >= maxResidentMemoryRebuilds {
						buildErr = errors.New("resident memory update did not settle after layout rebuild")
						break
					}
					assembly, buildErr = buildContext()
					if buildErr != nil {
						break
					}
				}
			}
			if buildErr != nil {
				failure = contextFailure(buildErr, store.FailureHostInternal)
				return "", started, errors.Join(overflowErr, buildErr)
			}
			history = assembly.History
			system = assembly.System
			memoryRevision = assembly.Manifest.MemorySHA
			notice = assembly
			for k, v := range routingAccept {
				notice.Accept[k] = v
			}
		} else if e.Memory != nil {
			snapshot, snapshotErr := (memorySource{e}).Snapshot(ctx)
			if snapshotErr != nil {
				return "", started, snapshotErr
			}
			memoryRevision = snapshot.Revision
			system += "\n\n" + snapshot.Text
		}
		pin := &memoryPin{view: memory.Pinned(memoryRevision)}
		messages := make([]provider.Message, len(history))
		for i, m := range history {
			native, projectionErr := projectProviderData(m.ProviderData, config.Provider, config.Model)
			if projectionErr != nil {
				return "", started, projectionErr
			}
			projected, mediaErr := projectHistoryMedia(config, m)
			if mediaErr != nil {
				return "", started, mediaErr
			}
			text, images, audio := projected.Text, projected.Images, projected.Audio
			if m.Role == "user" {
				text += contextmanager.OwnerNotes(m)
			}
			messages[i] = provider.Message{Role: m.Role, Text: text, ToolCallID: m.ToolCallID, ToolName: m.ToolName, Arguments: m.Arguments, ProviderData: native, Images: images, Audio: audio}
		}
		goal, promptGoal, goalErr := e.goalPrompt(ctx, id)
		seenGoal := &goalSeen{promptGoal}
		if goalErr != nil {
			return "", started, goalErr
		}
		var budget *contextmanager.Budget
		if e.Context != nil && !notice.Manifest.Budget.Unbounded {
			b := notice.Manifest.Budget
			if resident != nil {
				b.EstimatedInputTokens = b.Level()
			}
			budget = &b
		}
		noticeSent, notesErr := notes.add(history, messages, goal, notice.Warning, budget)
		if notesErr != nil {
			return "", started, notesErr
		}
		if !noticeSent {
			notice.Notice = ""
		}
		// The provider allows the native calls of the last response next. A
		// message that came while the request was built is read before that.
		if nativeRequested {
			steered, steerErr := e.taskSteering(ctx, id, run, inputKey, facts, &route)
			if steerErr == nil && !steered && next != nil {
				steered, steerErr = next(ctx, run, false)
			}
			if steerErr != nil {
				return "", started, steerErr
			}
			nativeRequested = false
			if steered {
				continue
			}
		}
		goalID, goalErr := e.GoalUsageTarget(ctx, id)
		if goalErr != nil {
			return "", started, goalErr
		}
		if goalID != "" && goalID != countedGoal {
			countedGoal = goalID
			if err = e.countGoalTurn(context.WithoutCancel(ctx), id, goalID); err != nil {
				return "", started, err
			}
		}
		modelStarted := time.Now()
		req := provider.Request{Provider: config.Provider, Model: config.Model, Thinking: config.Thinking, CacheRetention: config.CacheRetention, System: system, Messages: messages, Conversation: id, ContextWindow: config.ContextWindow}
		if len(config.NativeTools) > 0 {
			req.Native = &provider.NativeTools{Names: config.NativeTools, Record: func(m provider.Message) error {
				rows := []store.Message{nativeToolRow(m, run)}
				ids, err := e.Store.AppendBatch(context.WithoutCancel(ctx), id, rows)
				if err == nil {
					e.observeMessages(id, run, withIDs(rows, ids))
				}
				return err
			}}
		}
		result, callErr := e.Provider.Complete(ctx, req)
		modelDetail := config.Provider + "/" + config.Model
		if result.ServedModel != "" {
			modelDetail += "→" + result.ServedModel
		}
		if u := result.Usage; callErr == nil && u != nil {
			modelDetail += fmt.Sprintf(" in=%d out=%d", u.Input, u.Output)
			// Cache counts come from any provider that reports them; zero means not reported.
			if u.CacheRead+u.CacheWrite > 0 {
				modelDetail += fmt.Sprintf(" cache_read=%d cache_write=%d", u.CacheRead, u.CacheWrite)
			}
		}
		if callErr != nil {
			modelDetail += " error: " + clipText(callErr.Error(), 512)
		}
		e.recordRunEvent(ctx, run, id, "model", modelDetail, modelStarted, runEventStatus(callErr))
		if callErr != nil && provider.ContextOverflow(callErr) && !overflowRetried && e.Context != nil {
			// The provider counted more than the estimate: compact once and send
			// the request again in the same step.
			overflowErr, overflowRetried = callErr, true
			if resident != nil {
				rejectedTokens = notice.Manifest.Resolution.Tokens
				// The retry's BuildOverflowStep folds; nothing is accepted until a step is.
				step--
				continue
			}
			compactStarted := time.Now()
			_, compactErr := e.Context.CompactOverflow(ctx, id, baseSystem)
			e.recordRunEvent(ctx, run, id, "host", "overflow-compaction", compactStarted, runEventStatus(compactErr))
			if compactErr != nil {
				failure = contextFailure(compactErr, store.FailureContextCompaction)
				return "", started, errors.Join(callErr, compactErr)
			}
			step--
			continue
		}
		if callErr != nil {
			if overflowErr != nil {
				callErr = errors.Join(overflowErr, callErr)
			}
			failure = store.FailureModelProvider
			return "", started, callErr
		}
		if accountErr := e.AccountGoalUsage(context.WithoutCancel(ctx), id, goalID, result.Usage); accountErr != nil {
			return "", started, accountErr
		}
		if e.Context != nil && resident == nil {
			if err = e.Context.Delivered(context.WithoutCancel(ctx), id, notice); err != nil {
				return "", started, err
			}
		}
		if err = ctx.Err(); err != nil {
			return "", started, err
		}
		// A stopping Resident keeps this completion, takes no steering or goal
		// continuation, and ends at the next step top.
		stopping := false
		if resident != nil {
			if err = e.RequireResidentEpoch(ctx, id, resident.Epoch); errors.Is(err, ErrResidentOff) {
				stopping = true
			} else if err != nil {
				return "", started, err
			}
		}
		if !stopping {
			taskSteered, steerErr := e.taskSteering(ctx, id, run, inputKey, facts, &route)
			if steerErr != nil {
				return "", started, steerErr
			}
			if taskSteered {
				continue
			}
		}
		answered := len(result.ToolCalls) == 0 && len(result.NativeRows) == 0
		continueGoal := false
		finalNote := ""
		stepLimit := false
		if answered && !stopping {
			var goalErr error
			continueGoal, _, goalErr = e.GoalContinuation(ctx, id)
			if goalErr != nil {
				return "", started, goalErr
			}
			if continueGoal {
				awaiting, awaitErr := e.goalAwaitsWork(ctx, id)
				if awaitErr != nil {
					return "", started, awaitErr
				}
				switch {
				case awaiting:
					continueGoal = false
				case step == steps-1:
					continueGoal = false
					stepLimit = true
				case textContinuations == goalTextContinuationLimit:
					continueGoal = false
					finalNote = goalContinuationLimitNote
				}
			}
		}
		if next != nil && !stopping {
			var steered bool
			steered, err = next(ctx, run, answered && !continueGoal)
			if err != nil {
				return "", started, err
			}
			if steered {
				// No tool has been admitted. Discard this stale completion rather
				// than executing effects or publishing an answer without new input.
				continue
			}
		}
		if err = ctx.Err(); err != nil {
			return "", started, err
		}
		if u := result.Usage; resident != nil && u != nil {
			// Transient notes or another served model make the count true for
			// this request only: shown, but not reused as an anchor.
			model := config.Provider + "/" + config.Model
			if notes.size(history) != 0 || result.ServedModel != "" && result.ServedModel != config.Model {
				model = ""
			}
			if err = notice.RecordResidentUsage(id, model, int(u.Input+u.CacheRead+u.CacheWrite)); err != nil {
				return "", started, err
			}
		}
		assistant := store.Message{Role: "assistant", Text: result.Text, ProviderData: result.ProviderData, Source: assistantSource, RunID: run}
		if result.Text != "" {
			lastText = result.Text
		}
		if answered {
			if continueGoal {
				textContinuations++
				cue, cueErr := e.goalContinuationText(ctx, id, textContinuations)
				if cueErr != nil {
					return "", started, cueErr
				}
				cueSource := store.Source{Kind: "host", Event: "goal-continuation"}
				if cue, err = e.withEventNote(ctx, cue, route, cueSource); err != nil {
					return "", started, err
				}
				continuation := []store.Message{assistant, {Role: "user", Text: cue, Source: cueSource, RunID: run}}
				ids, stored, cueErr := e.appendGoalCue(ctx, id, continuation, notice.Accept)
				if cueErr != nil {
					return "", started, cueErr
				}
				if stored {
					overflowErr = nil
					e.observeMessages(id, run, withIDs(continuation, ids))
					continue
				}
				// The run ends like one without a goal; its intake is still open.
				if next != nil {
					steered, nextErr := next(ctx, run, true)
					if nextErr != nil {
						return "", started, nextErr
					}
					if steered {
						continue
					}
				}
			}
			if stepLimit {
				finalNote = e.suspendGoalAtStepLimit(context.WithoutCancel(ctx), id, steps)
			}
			if finalNote != "" {
				assistant.Text = withHostNote(result.Text, finalNote)
				if err = e.recordHostStop(ctx, run, id, finalNote); err != nil {
					return "", started, err
				}
			}
			runNotice := replyNotice(route, assistant.Text)
			if assistant.ID, err = e.Store.CompleteRun(ctx, run, assistant, runNotice == NoticeReply, notice.Accept); err != nil {
				return "", started, err
			}
			finished = true
			e.observeMessages(id, run, []store.Message{assistant})
			e.observeRun(ctx, EventRunFinished, id, run, "completed", runNotice)
			prepared = resident
			if resident != nil && len(routingAccept) == 0 && notes.size(history) == 0 {
				candidate = e.warmCandidate(req, result, modelStarted, *resident, notice.Manifest.MemoryBase, notice.Notes, runSystem)
			}
			e.maybeReflect(context.WithoutCancel(ctx), id)
			return assistant.Text, started, nil
		}
		textContinuations = 0
		var batch []store.Message
		if len(result.ToolCalls) > 0 || assistant.Text != "" {
			batch = append(batch, assistant)
		}
		nativeRows := make([]store.Message, len(result.NativeRows))
		for i, m := range result.NativeRows {
			nativeRows[i] = nativeToolRow(m, run)
		}
		if nativeRequested = len(nativeRows) > 0 && len(result.ToolCalls) == 0; nativeRequested {
			batch = append(batch, nativeRows...)
		} else {
			batch = append(nativeRows, batch...) // a call and its result stay together
		}
		seen := map[string]bool{}
		for _, call := range result.ToolCalls {
			if seen[call.ID] {
				return "", started, errors.New("duplicate tool call ID")
			}
			seen[call.ID] = true
			if call.ID == "" || call.Name != "python_repl" {
				return "", started, errors.New("invalid tool batch")
			}
			var args struct {
				Code *string `json:"code"`
			}
			if json.Unmarshal(call.Arguments, &args) != nil || args.Code == nil {
				return "", started, errors.New("invalid tool batch arguments")
			}
			batch = append(batch, store.Message{Role: "assistant", ToolCallID: call.ID, ToolName: call.Name, Arguments: string(call.Arguments), Source: assistantSource, RunID: run})
		}
		var ids []int64
		if ids, err = e.Store.AppendBatchStates(ctx, id, batch, notice.Accept); err != nil {
			return "", started, err
		}
		overflowErr = nil
		e.observeMessages(id, run, withIDs(batch, ids))
		for i, call := range result.ToolCalls {
			if call.Name != "python_repl" || call.ID == "" {
				return "", started, errors.New("invalid model tool call")
			}
			var args struct {
				Code *string `json:"code"`
			}
			if json.Unmarshal(call.Arguments, &args) != nil || args.Code == nil {
				return "", started, errors.New("invalid Python tool arguments")
			}
			toolStarted, toolDetail = time.Now(), call.Name
			e.observe(Event{Kind: EventToolStarted, ConversationID: id, RunID: run, ToolCallID: call.ID, ToolName: call.Name})
			if s.kernel == nil {
				toolDetail += " kernel-start"
			}
			if err = e.ensureKernel(ctx, id, s, config); err != nil {
				failure = store.FailureKernelStart
				if ctx.Err() == nil {
					err = errors.Join(err, e.recordKernelUnavailable(ctx, id, run, result.ToolCalls[i:], err))
				}
				return "", started, err
			}

			var skillReport *kernel.SkillRefresh
			if e.Skills != nil {
				report, refreshErr := s.kernel.RefreshSkills(ctx, skillSnapshot.PythonModules())
				if refreshErr != nil {
					failure = store.FailureExecute
					return "", started, refreshErr
				}
				skillReport = &report
				if report.RestartRequired {
					skipped, _ := json.Marshal(map[string]any{"error": "Configured skill source changed. This Python cell was NOT executed. Namespace retained; request an explicit owner restart (unsupported state may be lost), or revert the source.", "skills": report})
					var ids []int64
					if ids, err = e.Store.AppendBatch(ctx, id, []store.Message{{Role: "tool", Text: string(skipped), ToolCallID: call.ID, ToolName: call.Name, Source: toolSource, RunID: run}}); err != nil {
						return "", started, err
					}
					e.observeToolResult(id, run, ids[0], call.ID, call.Name, "error", toolStarted)
					e.recordRunEvent(ctx, run, id, "tool", toolDetail, toolStarted, "error")
					toolStarted = time.Time{}
					continue
				}
			}
			capturedImages := e.newCellImages(config)
			cellStarted := toolStarted
			s.kernel.SetHandler(func(callCtx context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
				callCtx = context.WithValue(callCtx, memoryPinKey{}, pin)
				callCtx = carryProjectInstructions(callCtx, ctx)
				callCtx = context.WithValue(callCtx, goalSeenKey{}, seenGoal)
				callCtx = context.WithValue(callCtx, artifactCellKey{}, artifactCell{toolCallID: call.ID, runID: run})
				result, err := e.capability(context.WithValue(callCtx, cellImagesKey{}, capturedImages), id, method, arguments)
				if slices.Contains(reflectionSignalMethods, method) {
					e.recordMemorySignal(callCtx, run, id, cellStarted, method, result, err)
				}
				return result, err
			})
			output, executeErr := s.kernel.Execute(ctx, *args.Code)
			if executeErr != nil {
				failure = store.FailureExecute
				_ = e.closeKernel(s)
				return "", started, fmt.Errorf("Python execution interrupted; effects may have occurred: %w", executeErr)
			}
			if skillReport != nil && len(skillReport.Warnings) == 0 && !skillReport.RestartRequired && skillReport.Stdout == "" && skillReport.Stderr == "" && skillReport.Error == "" {
				skillReport = nil
			}
			notice := takeRestoreNotice(s, skillSnapshot)
			images, imageErr := capturedImages.snapshot()
			if imageErr != nil {
				return "", started, imageErr
			}
			audio, media := capturedImages.taken()
			var toolResult any = output
			if skillReport != nil || notice != "" || media != nil {
				toolResult = struct {
					kernel.Result
					Skills     *kernel.SkillRefresh `json:"skills,omitempty"`
					HostNotice string               `json:"host_notice,omitempty"`
					Media      any                  `json:"media,omitempty"`
				}{output, skillReport, notice, media}
			}
			data, marshalErr := json.Marshal(toolResult)
			if marshalErr != nil {
				return "", started, marshalErr
			}
			var resultIDs []int64
			if resultIDs, err = e.Store.AppendBatch(ctx, id, []store.Message{{Role: "tool", Text: string(data), ToolCallID: call.ID, ToolName: call.Name, Images: images, Audio: audio, Source: toolSource, RunID: run}}); err != nil {
				return "", started, err
			}
			checkpoint, saveErr := s.kernel.Save(ctx)
			if saveErr != nil {
				toolDetail += " checkpoint-save"
				failure = store.FailureCheckpointSave
				return "", started, saveErr
			}
			checkpointData, saveErr := kernel.EncodeCheckpoint(checkpoint)
			if saveErr != nil {
				toolDetail += " checkpoint-encode"
				failure = store.FailureCheckpointEncode
				return "", started, saveErr
			}
			if saveErr = e.Store.PutState(ctx, "kernel/"+id, checkpointData); saveErr != nil {
				toolDetail += " checkpoint-store"
				failure = store.FailureCheckpointStore
				return "", started, saveErr
			}
			toolStatus := "ok"
			if output.Error != "" {
				toolStatus = "error"
			}
			e.observeToolResult(id, run, resultIDs[0], call.ID, call.Name, toolStatus, toolStarted)
			e.recordRunEvent(ctx, run, id, "tool", toolDetail, toolStarted, toolStatus)
			toolStarted = time.Time{}
		}
	}
	if err = ctx.Err(); err != nil {
		return "", started, err
	}
	note := e.suspendGoalAtStepLimit(context.WithoutCancel(ctx), id, steps)
	if err = e.recordHostStop(ctx, run, id, note); err != nil {
		return "", started, err
	}
	final := store.Message{Role: "assistant", Text: withHostNote(lastText, note), Source: assistantSource}
	runNotice := replyNotice(route, final.Text)
	if final.ID, err = e.Store.CompleteRun(ctx, run, final, runNotice == NoticeReply, nil); err != nil {
		return "", started, err
	}
	finished = true
	e.observeMessages(id, run, []store.Message{final})
	e.observeRun(ctx, EventRunFinished, id, run, "completed", runNotice)
	prepared = resident
	e.maybeReflect(context.WithoutCancel(ctx), id)
	return final.Text, started, nil
}
func (e *Engine) Close() error {
	e.closeResidentControl()
	e.closeBoardData()
	e.mu.Lock()
	e.closed = true
	e.warm = nil
	sessions := make([]*session, 0, len(e.sessions))
	for _, s := range e.sessions {
		if s.cancel != nil {
			s.cancel()
		}
		sessions = append(sessions, s)
	}
	e.mu.Unlock()
	var err error
	for _, s := range sessions {
		s.gate <- struct{}{}
		err = errors.Join(err, e.closeKernel(s))
		<-s.gate
	}
	return err
}

func (e *Engine) capability(ctx context.Context, id, method string, args json.RawMessage) (_ json.RawMessage, callErr error) {
	defer func() { callErr = withContract(method, args, callErr) }()
	ctx = context.WithValue(ctx, memoryConversationKey{}, id)
	if strings.HasPrefix(method, "recall.") {
		return e.recallCapability(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "memory.") {
		if none, err := e.memoryNone(ctx, id); err != nil {
			return nil, err
		} else if none {
			return nil, fmt.Errorf("%s: unavailable, this subagent runs with memory none", method)
		}
	}
	if strings.HasPrefix(method, "sessions.") {
		return e.sessionCapability(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "reminders.") {
		return e.reminderCapability(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "harness.") || strings.HasPrefix(method, "goals.") {
		return e.harnessCapability(ctx, id, method, args)
	}
	if method == "context.status" {
		status, err := e.compactionStatus(ctx, id)
		if err != nil {
			return nil, err
		}
		return json.Marshal(status)
	}
	if method == "context.dump" {
		path := provider.RequestDumpPath(e.Config.RequestDumps, id)
		if e.Config.RequestDumps == "" || path == "" {
			return nil, errors.New("context.dump: request dumps are not configured for this conversation")
		}
		config, err := e.modelConfig(ctx, id)
		if err != nil {
			return nil, err
		}
		if config.Provider == provider.ClaudeCLIProvider {
			return nil, errors.New("context.dump: claude-cli builds its own request; it is not captured")
		}
		if _, err := os.Lstat(path); err != nil {
			return nil, fmt.Errorf("context.dump: no provider request captured for this conversation yet: %w", err)
		}
		return json.Marshal(map[string]string{"path": path})
	}
	if method == "models.search" {
		return e.findModels(args)
	}
	if method == "models.list" {
		return json.Marshal(e.Catalog())
	}
	if strings.HasPrefix(method, "mcp.") {
		return e.mcpCapability(ctx, method, args)
	}
	if strings.HasPrefix(method, "shell.") {
		return e.processCapability(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "skills.") {
		return e.skillCapability(ctx, id, method, args)
	}
	if method == "video.view" || method == "audio.attach" {
		return e.mediaCapability(ctx, id, method, args)
	}
	if method == "artifacts.publish" {
		return e.publishArtifact(ctx, id, args)
	}
	if strings.HasPrefix(method, "files.") && method != "files.send" || method == "images.attach" {
		return e.fileCapability(ctx, method, args)
	}
	if method == "capabilities.describe" || method == "capabilities.search" {
		var a struct {
			Method string `json:"method"`
			Query  string `json:"query"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, argumentError{err}
		}
		if method == "capabilities.search" {
			return json.Marshal(capabilitiesMatching(a.Query))
		}
		item, ok := capabilityCatalog[a.Method]
		if !ok {
			return nil, fmt.Errorf("unknown capability %q", a.Method)
		}
		return json.Marshal(item)
	}
	if strings.HasPrefix(method, "slack.") {
		if _, ok := capabilityCatalog[method]; !ok {
			return nil, fmt.Errorf("unknown capability %q", method)
		}
		if method == "slack.reply" {
			if err := e.refuseResidentSlackReply(ctx, id); err != nil {
				return nil, err
			}
		}
		if e.Slack == nil {
			return nil, errors.New("Slack transport not configured")
		}
		if method == "slack.reply" {
			var err error
			if args, err = slackReplyArgs(ctx, args); err != nil {
				return nil, err
			}
		}
		return e.Slack(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "agents.") || strings.HasPrefix(method, "jobs.") {
		return e.taskCapability(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "board.") {
		if method == "board.publish" || strings.HasPrefix(method, "board.source.") {
			return e.boardDataCall(ctx, id, method, args)
		}
		return e.BoardCall(ctx, id, method, args)
	}
	if strings.HasPrefix(method, "reflection.") {
		return e.reflectionCapability(ctx, id, method, args)
	}
	if method == "resident.reply" || method == "resident.react" || method == "resident.restore_routing" {
		return e.residentActionCall(ctx, id, method, args)
	}
	if method == "resident.action" {
		return e.residentActionRead(ctx, id, args)
	}
	if method == "resident.turn_off" {
		return e.residentTurnOffCall(ctx, id, args)
	}
	if method == "resident.settings" {
		value, err := e.residentSettingsCall(ctx, id, args)
		if err != nil {
			return nil, err
		}
		return json.Marshal(value)
	}
	if strings.HasPrefix(method, "memory.") {
		if value, handled, err := e.reflectorMemoryCapability(ctx, id, method, args); handled || err != nil {
			return value, err
		}
	}
	if method == "memory.list" {
		return e.memoryListCapability(ctx, args)
	}
	if method == "memory.stats" {
		return e.memoryStatsCapability(ctx, args)
	}
	if method == "memory.write" || method == "memory.edit" || method == "memory.append" {
		return e.memoryChangeCapability(ctx, id, method, args)
	}
	var a struct {
		Path         string `json:"path"`
		Content      string `json:"content"`
		Message      string `json:"message"`
		Instructions string `json:"instructions"`
		Limit        *int   `json:"limit"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, argumentError{err}
	}
	var value any
	var err error
	switch method {
	case "runtime.info":
		if err := strictHarnessJSON(args, &struct{}{}); err != nil {
			return nil, argumentError{err}
		}
		config, loadErr := e.modelConfig(ctx, id)
		if loadErr != nil {
			return nil, loadErr
		}
		info := runtimeReport(ctx, config)
		info.Conversation = id
		value = info
	case "cache.retention":
		value, err = e.cacheRetentionCall(ctx, id, args)
	case "files.send":
		if e.SendFile == nil {
			return nil, errors.New("file delivery unavailable")
		}
		var local *LocalFile
		local, err = e.SendFile(ctx, id, a.Path, a.Message)
		value = "queued for delivery"
		if local != nil {
			local.Route, local.Status, local.Note = "local", "stored", localFileNote
			value = local
		}
	case "memory.read":
		if e.Memory == nil {
			return nil, errors.New("memory unavailable")
		}
		var view memory.View
		if view, err = e.memoryView(ctx); err != nil {
			return nil, err
		}
		value, err = e.Memory.ReadView(ctx, view, a.Path)
		// Usage is best effort. A metrics failure must not block a committed read.
		if err == nil && e.Store != nil && ctx.Err() == nil {
			_ = e.Store.RecordMemoryRead(ctx, a.Path, time.Now())
		}
		if text, ok := value.(string); ok && err == nil {
			e.sawMemory(id, a.Path, &text)
		} else if errors.Is(err, os.ErrNotExist) {
			e.sawMemory(id, a.Path, nil)
		}
	case "memory.search":
		if e.Memory == nil {
			return nil, errors.New("memory unavailable")
		}
		var search struct {
			Query string `json:"query"`
		}
		if err = strictHarnessJSON(args, &search); err != nil {
			return nil, argumentError{err}
		}
		var view memory.View
		if view, err = e.memoryView(ctx); err != nil {
			return nil, err
		}
		value, err = e.Memory.SearchView(ctx, view, search.Query)
	case "memory.delete":
		if e.Memory == nil {
			return nil, errors.New("memory unavailable")
		}
		if strings.TrimSpace(a.Message) == "" {
			a.Message = "Delete agent memory file"
		}
		if err = e.agreementGuard(ctx, id, method, a.Path); err != nil {
			return nil, err
		}
		_, err = pinnedCommit(ctx, func() (string, error) {
			revision, err := e.Memory.DeleteAt(ctx, "", a.Path, withWriter(a.Message, id))
			if err == nil {
				e.sawMemory(id, a.Path, nil)
			}
			return revision, err
		}, func(v memory.View, commit string) memory.View { return v.Deleted(commit, a.Path) })
		if err == nil {
			err = e.memoryCommitted(ctx, id)
		}
		value = "committed"
	case "memory.log":
		if e.Memory == nil {
			return nil, errors.New("memory unavailable")
		}
		var view memory.View
		if view, err = e.memoryView(ctx); err != nil {
			return nil, err
		}
		value, err = e.Memory.LogAt(ctx, view.Revision(), a.Path, intOr(a.Limit, 20))
	case "kernel.checkpoint":
		data, err := e.Store.GetState(ctx, "kernel/"+id)
		if err != nil || len(data) <= spillThreshold {
			return data, err
		}
		spilled, err := e.spill(data, fmt.Sprintf("The %d-byte checkpoint exceeds the %d-byte host bridge limit and was saved whole to result_file.path; load it with json.load.", len(data), spillThreshold))
		if err != nil {
			return nil, fmt.Errorf("kernel.checkpoint: the %d-byte checkpoint exceeds the host bridge limit and could not be saved: %w", len(data), err)
		}
		return json.Marshal(spilled)
	case "context.inspect", "context.compact":
		if e.Context == nil {
			return nil, errors.New("context unavailable")
		}
		if method == "context.compact" {
			value, err = e.requestCompaction(ctx, id, a.Instructions)
		} else {
			value, err = e.ContextInspection(ctx, id)
		}
	case "session.notes.read":
		if e.Context != nil {
			value, err = e.Context.Notes(ctx, id)
			break
		}
		raw, readErr := e.Store.GetState(ctx, "notes/"+id)
		if readErr != nil {
			return nil, readErr
		}
		if len(raw) == 0 {
			return json.RawMessage(`""`), nil
		}
		return raw, nil
	case "session.notes.write":
		if e.Context != nil {
			if err = e.Context.SetNotes(ctx, id, a.Content); err == nil {
				e.noteMemoryChange(context.WithoutCancel(ctx))
			}
			value = "saved"
			break
		}
		if len(a.Content) > 16000 {
			return nil, errors.New("session notes exceed 16000 bytes")
		}
		raw, _ := json.Marshal(a.Content)
		err = e.Store.PutState(ctx, "notes/"+id, raw)
		value = "saved"
	case "capabilities":
		items := capabilitiesMatching("")
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, item.Name)
		}
		value = names
	default:
		return nil, fmt.Errorf("unknown capability %q", method)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// Missing results are visible uncertainty, never permission to replay code.
func (e *Engine) reconcileTools(ctx context.Context, id string) error {
	pending, err := e.Store.PendingToolCalls(ctx, id)
	if err != nil {
		return err
	}
	var repairs []store.Message
	for _, m := range pending {
		repairs = append(repairs, store.Message{Role: "tool", ToolCallID: m.ToolCallID, ToolName: m.ToolName, Text: `{"error":"Execution was interrupted before a durable result. Effects may have occurred; do not automatically replay this call."}`, Source: store.Source{Kind: "tool", Event: "interrupted"}})
	}
	if len(repairs) == 0 {
		return nil
	}
	ids, err := e.Store.AppendBatch(ctx, id, repairs)
	if err != nil {
		return err
	}
	for i, m := range repairs {
		e.observeToolResult(id, "", ids[i], m.ToolCallID, m.ToolName, "interrupted", time.Time{})
	}
	return nil
}

// recordRunEvent stores timing metadata after a call completes. It is
// diagnostic only: a failed write never changes the run. A tool call whose
// cell raised a Python exception or was not executed has status "error".
func (e *Engine) recordRunEvent(ctx context.Context, run, id, kind, detail string, started time.Time, status string) {
	_ = e.Store.RecordRunEvent(context.WithoutCancel(ctx), store.RunEvent{RunID: run, ConversationID: id, Kind: kind, Status: status, StartedNS: started.UnixNano(), FinishedNS: started.UnixNano() + int64(time.Since(started)), Detail: detail})
}

// recordMemorySignal stores a usage signal for a memory or recall call made
// by a run's cell: operation, outcome and, for a successful search, the match
// count; never the query, path, content or error text. The event is stamped
// with zero duration at the cell's start, so it adds nothing to measured time,
// and its status stays "ok" so a failed call is not counted again beside the
// cell's own tool event.
func (e *Engine) recordMemorySignal(ctx context.Context, run, id string, cellStarted time.Time, method string, result json.RawMessage, err error) {
	if ctx.Err() != nil {
		return
	}
	detail := method + " ok"
	if err != nil || len(result) > kernel.MaxHostBytes {
		detail = method + " error"
	} else if strings.HasSuffix(method, ".search") {
		var matches []json.RawMessage
		if method == "recall.search" && len(result) > 0 && result[0] == '{' {
			var page struct {
				Hits json.RawMessage `json:"hits"`
			}
			if json.Unmarshal(result, &page) == nil {
				result = page.Hits
			}
		}
		if json.Unmarshal(result, &matches) == nil {
			if len(matches) == 0 {
				detail += " empty"
			} else {
				detail += fmt.Sprintf(" matches=%d", len(matches))
			}
		}
	}
	at := cellStarted.UnixNano()
	_ = e.Store.RecordRunEvent(ctx, store.RunEvent{RunID: run, ConversationID: id, Kind: "host", Status: "ok", StartedNS: at, FinishedNS: at, Detail: detail})
}

func runEventStatus(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case err != nil:
		return "error"
	}
	return "ok"
}

var (
	assistantSource = store.Source{Kind: "assistant"}
	toolSource      = store.Source{Kind: "tool"}
)

// inputSource is the source of a run's input row. Task work carries the
// source recorded at admission; Slack input is a peer's when the transport
// marked it so (input.WithPeer); any other keyed input is owner input
// delivered directly to the engine (Slack, CLI chat).
func (e *Engine) inputSource(ctx context.Context, inputKey string) (store.Source, error) {
	switch {
	case strings.HasPrefix(inputKey, "task:"):
		if e.Tasks == nil {
			return store.Source{}, nil
		}
		return e.Tasks.InputSource(ctx, inputKey)
	case strings.HasPrefix(inputKey, "slack:"):
		// Relation owner marks the sender as checked by the Slack adapter;
		// rows from before it existed may also hold peer messages. A late
		// file amendment is the adapter's text, not a request.
		source := store.Source{Kind: "owner", Via: "slack", Relation: "owner"}
		if input.Peer(ctx) {
			source = store.Source{Kind: "channel", Via: "slack", Relation: "peer"}
		}
		if input.AttachmentUpdate(ctx) {
			source.Event = "attachment-update"
		}
		return source, nil
	}
	return store.Source{Kind: "owner"}, nil
}

func (e *Engine) RespondInput(ctx context.Context, id, inputKey, text string) (string, error) {
	return e.respond(ctx, id, text, nil, nil, inputKey)
}
func (e *Engine) CompletedResponse(ctx context.Context, inputKey string) (string, bool, error) {
	return e.Store.CompletedResponse(ctx, inputKey)
}

// recordHostStop durably marks a run the host stopped (step limit, goal pause)
// before its final is committed, so a host-event turn still posts the note.
func (e *Engine) recordHostStop(ctx context.Context, run, id, note string) error {
	now := time.Now().UnixNano()
	return e.Store.RecordRunEvent(ctx, store.RunEvent{RunID: run, ConversationID: id, Kind: "host", Status: "ok", StartedNS: now, FinishedNS: now, Detail: store.HostStopPrefix + note})
}

// HostStopNote is tasks.HostStopEngine.
func (e *Engine) HostStopNote(ctx context.Context, inputKey string) (string, error) {
	return e.Store.HostStopNote(ctx, inputKey)
}

func (e *Engine) InputReceipt(ctx context.Context, key string) (string, string, error) {
	return e.Store.InputReceipt(ctx, key)
}

func intOr(value *int, fallback int) int {
	if value == nil {
		return fallback
	}
	return *value
}

// Catalog is the startup catalog plus the models providers loaded since, with
// the context sizes the next run uses.
func (e *Engine) Catalog() []provider.Model {
	return e.ContextSizes.Apply(e.StandardCatalog())
}

// StandardCatalog is Catalog with the providers' own sizes.
func (e *Engine) StandardCatalog() []provider.Model {
	if e.LoadedModels == nil {
		return e.Models
	}
	return append(slices.Clone(e.Models), e.LoadedModels()...)
}

func projectHistoryMedia(config Config, m store.Message) (store.Message, error) {
	text, images, err := fitHistoryImages(m.Text, m.Images)
	if err != nil {
		return store.Message{}, err
	}
	m.Text, m.Images, m.Audio, err = projectMedia(config, m.Role, text, images, m.Audio)
	return m, err
}

func nativeToolRow(m provider.Message, run string) store.Message {
	return store.Message{Role: m.Role, Text: m.Text, Source: store.Source{Kind: "host", Event: "native-tool"}, RunID: run}
}
