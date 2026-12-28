package provider

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

const (
	// AgyProvider routes requests to the owner's logged-in Google Antigravity CLI
	// (agy) over ACP. agy owns the model loop and its conversation; Stead offers
	// python_repl as an MCP tool and mirrors the conversation in its history.
	AgyProvider = "agy"
	// agyToolName is how agy names the python_repl tool of the MCP server "stead".
	agyToolName = "mcp_stead_python_repl"
)

var agyEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// agyToolDeadline is how long a held tools/call can still be answered: agy
// 1.5.21 abandons an MCP call after 3 minutes and continues the turn without
// it. An older call is replayed in a fresh session instead.
var agyToolDeadline = 3*time.Minute - 10*time.Second

// AgyEnvironment selects the variables agy needs to find its own login. API
// keys are never passed, so agy cannot switch to key-based billing.
func AgyEnvironment(environ []string) []string {
	return cliEnvironment(environ, "PATH", "HOME", "USER", "LOGNAME", "LANG", "TMPDIR", "SSL_CERT_FILE")
}

// Agy runs one `agy acp` process and session per Stead conversation, parked
// between steps like ClaudeCLI. A model tool call reaches Stead as an MCP
// tools/call through MCPCommand (a relay to a per-process unix socket); the
// call stays open until the next step brings Stead's result. With Sessions,
// agy keeps each conversation's session in a data dir under Home, and a new
// process resumes it after the parked one is gone.
type Agy struct {
	Command string
	Env     []string
	// MCPCommand is the argv of the stdio-to-socket relay; "--socket PATH" is appended.
	MCPCommand []string
	// MaxParked bounds parked processes (default 4); IdleTimeout reaps them (default 10 minutes).
	MaxParked   int
	IdleTimeout time.Duration
	// Home holds one agy data dir per conversation; Sessions records their sessions.
	Home     string
	Sessions *store.Store

	conversations cliConversations

	mu      sync.Mutex
	parked  map[string]*agyProc
	active  map[*agyProc]bool
	parkSeq uint64
	closed  bool
	catalog []Model
	loading *agyLoad
}

// agyLoad is a catalog load that later callers join. err is set before done
// closes, and stays nil when the loading caller was cancelled.
type agyLoad struct {
	done chan struct{}
	err  error
}

// agyModelEntry is one of ACP session/new's availableModels.
type agyModelEntry struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

// agyCatalog turns agy's model ids into base models: an effort suffix becomes
// a thinking level of its base model.
func agyCatalog(available []agyModelEntry) []Model {
	var models []Model
	index := map[string]int{}
	for _, m := range available {
		id, name, level := m.ModelID, m.Name, ""
		for _, effort := range agyEfforts {
			if base, ok := strings.CutSuffix(id, "-"+effort); ok {
				id, level = base, effort
				if i := strings.LastIndex(name, " ("); i > 0 {
					name = name[:i]
				}
				break
			}
		}
		i, ok := index[id]
		if !ok {
			// Status replaces the window with the one agy reports.
			index[id], i = len(models), len(models)
			models = append(models, Model{Provider: AgyProvider, ID: id, Name: name + " (agy)", ContextWindow: 200000, Input: []string{"text", "image"}, OwnsContext: true})
		}
		if level != "" && !slices.Contains(models[i].ThinkingLevels, level) {
			models[i].ThinkingLevels = append(models[i].ThinkingLevels, level)
			models[i].Reasoning = true
		}
	}
	for i := range models {
		slices.SortFunc(models[i].ThinkingLevels, func(a, b string) int { return slices.Index(agyEfforts, a) - slices.Index(agyEfforts, b) })
	}
	return models
}

// Status starts agy in a throw-away data dir and opens a session without a
// prompt: the session lists the account's models, or fails when logged out.
// Selecting each model makes agy report its context window. It makes no model
// request.
func (a *Agy) Status(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	p, err := a.start(ctx, agyConfig{toolsDisabled: true}, "", "")
	if err != nil {
		return nil, err
	}
	defer p.reap()
	// The model switches below are bounded like the handshake.
	stopped := context.AfterFunc(ctx, p.stop)
	defer stopped()
	var available []agyModelEntry
	if json.Unmarshal(p.models, &available) != nil || len(available) == 0 {
		return nil, errors.New("provider failed (agy_protocol): agy listed no models")
	}
	models := agyCatalog(available)
	// agy sends usage_update with the window only when it changes, after the
	// config_option_update of the model switch that changed it.
	windows := map[string]int{}
	current, size := "", 0
	p.observe = func(params json.RawMessage) {
		var update struct {
			Update struct {
				Kind    string `json:"sessionUpdate"`
				Size    int    `json:"size"`
				Options []struct {
					ID    string `json:"id"`
					Value string `json:"currentValue"`
				} `json:"configOptions"`
			} `json:"update"`
		}
		_ = json.Unmarshal(params, &update)
		switch update.Update.Kind {
		case "usage_update":
			size = update.Update.Size
		case "config_option_update":
			for _, o := range update.Update.Options {
				if o.ID == "model" && o.Value != current {
					if current != "" {
						windows[current] = size
					}
					current = o.Value
				}
			}
		}
	}
	// The repeated first model flushes the updates of the last switch.
	for _, m := range append(slices.Clone(models), models[0]) {
		if _, err = p.call(ctx, "session/set_config_option", map[string]any{"sessionId": p.session, "configId": "model", "value": m.ID}); err != nil {
			return nil, err
		}
	}
	if current != "" {
		windows[current] = size
	}
	for i := range models {
		if w := windows[models[i].ID]; w > 0 {
			models[i].ContextWindow = w
		}
	}
	a.mu.Lock()
	a.catalog = models
	a.mu.Unlock()
	return slices.Clone(models), nil
}

// Models returns the catalog loaded so far, without starting agy: agy needs
// the network and a login, so it is loaded only once an agy model is asked for
// or an agent looks for models.
func (a *Agy) Models() []Model {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.catalog)
}

// load returns the cached catalog, loading it on first use. Parallel callers
// share one load.
func (a *Agy) load(ctx context.Context) ([]Model, error) {
	for {
		a.mu.Lock()
		if a.catalog != nil {
			defer a.mu.Unlock()
			return slices.Clone(a.catalog), nil
		}
		load := a.loading
		if load == nil {
			if err := ctx.Err(); err != nil {
				a.mu.Unlock()
				return nil, err
			}
			load = &agyLoad{done: make(chan struct{})}
			a.loading = load
			a.mu.Unlock()
			models, err := a.Status(ctx)
			if ctx.Err() == nil {
				load.err = err
			}
			a.mu.Lock()
			a.loading = nil
			a.mu.Unlock()
			close(load.done)
			return models, err
		}
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-load.done:
			if load.err != nil {
				return nil, load.err
			}
		}
	}
}

func (a *Agy) ValidateModel(ctx context.Context, provider, model, thinking string) error {
	models, err := a.load(ctx)
	if err != nil {
		return err
	}
	var found *Model
	for i := range models {
		if models[i].ID == model {
			found = &models[i]
		}
	}
	if provider != AgyProvider || found == nil {
		return errors.New("provider failed (unknown_model): model is not in the agy catalog")
	}
	if thinking != "" && !slices.Contains(found.ThinkingLevels, thinking) {
		return fmt.Errorf("provider failed (unsupported_thinking): agy %s supports %s", model, strings.Join(found.ThinkingLevels, ", "))
	}
	return nil
}

func (a *Agy) ValidateAuthorization(ctx context.Context, provider, model, thinking string) error {
	if _, err := a.Status(ctx); err != nil {
		return err
	}
	return a.ValidateModel(ctx, provider, model, thinking)
}

// agyConfig is what a process was started with; any change needs a new process.
type agyConfig struct {
	system, model, thinking string
	toolsDisabled           bool
}

// agyCall is a tools/call held open on the MCP connection until Stead's result arrives.
type agyCall struct {
	id    string
	code  string
	since time.Time
	reply func(result any) error
}

// agyProc is one `agy acp` process with one session. seen is the encoded
// request history of its last step, last that step's result and pending the
// call it returned.
type agyProc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan []byte
	calls    chan agyCall
	ready    chan struct{}
	halt     chan struct{}
	done     chan struct{}
	exited   chan struct{}
	stop     func()
	reap     func()
	config   agyConfig
	session  string
	resumed  bool
	models   json.RawMessage
	nextID   int
	promptID int
	started  time.Time
	used     time.Time
	seen     [][]byte
	last     Result
	pending  *agyCall
	// parking is the token of the current parking (0 when not parked) and
	// disarm cancels its retirement; both are guarded by Agy.mu.
	parking uint64
	disarm  func()
	// observe sees the session updates read while waiting for a response.
	observe func(params json.RawMessage)
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// agyAgent is the custom agent: it replaces agy's system prompt, excludes
// built-in tools and the owner's customizations, and its only MCP server is
// the data dir's "stead". agy fixes the agent when it creates a session, so
// Stead's system prompt is not part of it: it is appended to every session/new
// and session/resume, where the latest append replaces the earlier one.
func agyAgent(cfg agyConfig) string {
	inherit := "false"
	if !cfg.toolsDisabled {
		inherit = "true"
	}
	return "---\nname: stead\ndescription: Stead conversation agent\nmainAgent: true\nsubagent: false\nexcludeDefaultComponents: true\ninheritCustomizations: false\ninheritMcp: " +
		inherit + "\ntools: []\n---\n# Stead\n"
}

// start runs agy on the data dir under dir, or in a throw-away one when dir is
// empty, and opens a session: it resumes session resume when agy still has it,
// else it starts a new one. The MCP socket lives in a short per-process temp
// dir (unix socket paths are limited to 104 bytes on macOS), so mcp_config.json
// is rewritten at every start.
func (a *Agy) start(ctx context.Context, cfg agyConfig, dir, resume string) (*agyProc, error) {
	temp, err := os.MkdirTemp("", "stead-agy-")
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir = temp
	} else {
		err = conversationDir(dir)
	}
	work, gemini := filepath.Join(dir, "work"), filepath.Join(dir, "gemini")
	agents := filepath.Join(work, ".agents", "agents")
	if err == nil && resume == "" {
		// A new session replaces the conversation's earlier ones.
		err = os.RemoveAll(gemini)
	}
	if err == nil {
		err = os.MkdirAll(agents, 0o700)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Join(gemini, "config"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(agents, "stead.md"), []byte(agyAgent(cfg)), 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(temp, agyOwnerFile), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	var listener net.Listener
	p := &agyProc{lines: make(chan []byte, 64), calls: make(chan agyCall), ready: make(chan struct{}), halt: make(chan struct{}), done: make(chan struct{}), exited: make(chan struct{}), config: cfg}
	if err == nil && !cfg.toolsDisabled {
		socket := filepath.Join(temp, "mcp.sock")
		server := map[string]any{"command": a.MCPCommand[0], "args": append(slices.Clone(a.MCPCommand[1:]), "--socket", socket)}
		data, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"stead": server}})
		if err = os.WriteFile(filepath.Join(gemini, "config", "mcp_config.json"), data, 0o600); err == nil {
			listener, err = net.Listen("unix", socket)
		}
	}
	if err != nil {
		os.RemoveAll(temp)
		return nil, err
	}
	cmd := exec.Command(a.Command, "acp", "--gemini-dir", gemini, "--disable-telemetry", "--include-default-customizations=false", "--agent", "stead")
	// Conversations keep their sessions for hours: agy must not update itself under them.
	cmd.Dir, cmd.Env = work, append(slices.Clone(a.Env), "AGY_CLI_DISABLE_AUTO_UPDATE=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	var stdout io.ReadCloser
	if err == nil {
		stdout, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		if listener != nil {
			listener.Close()
		}
		os.RemoveAll(temp)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("provider failed (agy_missing): agy is not installed or not on PATH")
		}
		return nil, fmt.Errorf("start agy: %w", err)
	}
	now := time.Now()
	p.cmd, p.stdin, p.started, p.used = cmd, stdin, now, now
	group := -cmd.Process.Pid
	var stopOnce, reapOnce sync.Once
	var deadline time.Time
	var killTimer *time.Timer
	p.stop = func() {
		stopOnce.Do(func() {
			close(p.halt)
			deadline = time.Now().Add(5 * time.Second)
			_ = syscall.Kill(group, syscall.SIGTERM)
			_ = stdin.Close()
			killTimer = time.AfterFunc(5*time.Second, func() { _ = syscall.Kill(group, syscall.SIGKILL) })
		})
	}
	groupAlive := func() bool { return syscall.Kill(group, 0) == nil }
	// reap returns when the process group is gone. A conversation's data dir,
	// with agy's session, stays for the next process.
	p.reap = func() {
		reapOnce.Do(func() {
			p.stop()
			close(p.done)
			if listener != nil {
				listener.Close()
			}
			_ = cmd.Wait()
			<-p.exited
			for groupAlive() && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if groupAlive() {
				_ = syscall.Kill(group, syscall.SIGKILL)
				for i := 0; groupAlive() && i < 50; i++ {
					time.Sleep(20 * time.Millisecond)
				}
			}
			killTimer.Stop()
			os.RemoveAll(temp)
		})
	}
	go func() {
		defer close(p.exited)
		defer close(p.lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 64<<20)
		for scanner.Scan() {
			select {
			case p.lines <- slices.Clone(scanner.Bytes()):
			case <-p.done:
				return
			}
		}
	}()
	if listener != nil {
		go p.serveMCP(listener)
	}
	// The handshake is bounded; stopping the process unblocks a stalled write.
	hctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stopped := context.AfterFunc(hctx, p.stop)
	err = p.handshake(hctx, resume)
	if !stopped() && err == nil {
		err = hctx.Err()
	}
	if err != nil {
		p.reap()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, errors.New("provider failed (agy_timeout): agy did not start a session within a minute")
		}
		return nil, err
	}
	return p, nil
}

// serveMCP is the MCP server agy reaches through the relay. It answers the
// handshake itself and hands each tools/call to the running step.
func (p *agyProc) serveMCP(listener net.Listener) {
	var readyOnce sync.Once
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			go func() { <-p.halt; conn.Close() }()
			var mu sync.Mutex
			send := func(id json.RawMessage, key string, value any) error {
				data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, key: value})
				if err != nil {
					return err
				}
				mu.Lock()
				defer mu.Unlock()
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				_, err = conn.Write(append(data, '\n'))
				return err
			}
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(make([]byte, 64<<10), 64<<20)
			for scanner.Scan() {
				var msg struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params struct {
						ProtocolVersion string `json:"protocolVersion"`
						Name            string `json:"name"`
						Arguments       struct {
							Code *string `json:"code"`
						} `json:"arguments"`
					} `json:"params"`
				}
				if json.Unmarshal(scanner.Bytes(), &msg) != nil || len(msg.ID) == 0 {
					continue
				}
				switch msg.Method {
				case "initialize":
					send(msg.ID, "result", map[string]any{"protocolVersion": msg.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "stead", "version": "1"}})
				case "tools/list":
					tool := maps.Clone(claudeTool)
					// Without alwaysLoad agy hides the tool behind a lazy loader the agent cannot use.
					tool["_meta"] = map[string]bool{"antigravity/alwaysLoad": true}
					send(msg.ID, "result", map[string]any{"tools": []any{tool}})
					readyOnce.Do(func() { close(p.ready) })
				case "ping":
					send(msg.ID, "result", map[string]any{})
				case "tools/call":
					if msg.Params.Name != "python_repl" || msg.Params.Arguments.Code == nil {
						send(msg.ID, "error", map[string]any{"code": -32602, "message": "unknown tool or missing code"})
						continue
					}
					id := msg.ID
					call := agyCall{id: "agy_" + randomID(), code: *msg.Params.Arguments.Code, since: time.Now(), reply: func(result any) error { return send(id, "result", result) }}
					select {
					case p.calls <- call:
					case <-p.done:
						return
					}
				default:
					send(msg.ID, "error", map[string]any{"code": -32601, "message": "method not found"})
				}
			}
		}()
	}
}

type acpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *agyProc) write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err = p.stdin.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write agy input: %w", err)
	}
	return nil
}

func (p *agyProc) request(method string, params any) (int, error) {
	p.nextID++
	return p.nextID, p.write(map[string]any{"jsonrpc": "2.0", "id": p.nextID, "method": method, "params": params})
}

func (p *agyProc) next(ctx context.Context) (acpMessage, error) {
	select {
	case <-ctx.Done():
		return acpMessage{}, ctx.Err()
	case line, ok := <-p.lines:
		if !ok {
			return acpMessage{}, errors.New("provider failed (agy_exited): agy exited unexpectedly")
		}
		var msg acpMessage
		if json.Unmarshal(line, &msg) != nil {
			return acpMessage{}, errors.New("provider failed (agy_protocol): agy wrote malformed JSON-RPC")
		}
		return msg, nil
	}
}

func acpFailure(method string, e *struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}) error {
	if e.Code == -32000 && strings.Contains(e.Message, "Authentication required") {
		return errors.New("provider failed (agy_logged_out): run agy and sign in with Google")
	}
	// agy's message is not passed on: it is upstream text Stead cannot vet.
	return fmt.Errorf("provider failed (agy_error): agy %s failed with JSON-RPC error %d", method, e.Code)
}

var errAgyResume = errors.New("provider failed (agy_resume): agy could not resume the session")

// agyStops maps ACP stop reasons other than end_turn and refusal to failure codes.
var agyStops = map[string]string{"max_tokens": "agy_max_tokens", "max_turn_requests": "agy_max_turn_requests", "cancelled": "agy_cancelled"}

// call sends a request and waits for its response; nothing else is in flight
// during the handshake, so other messages are notifications to skip.
func (p *agyProc) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id, err := p.request(method, params)
	if err != nil {
		return nil, err
	}
	for {
		msg, err := p.next(ctx)
		if err != nil {
			return nil, err
		}
		if msg.Method != "" && len(msg.ID) > 0 {
			p.reject(msg)
			continue
		}
		if msg.Method == "session/update" && p.observe != nil {
			p.observe(msg.Params)
		}
		if msg.Method == "" && string(msg.ID) == fmt.Sprint(id) {
			if msg.Error != nil {
				return nil, acpFailure(method, msg.Error)
			}
			return msg.Result, nil
		}
	}
}

func (p *agyProc) handshake(ctx context.Context, resume string) error {
	raw, err := p.call(ctx, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": false, "writeTextFile": false}, "terminal": false}})
	if err != nil {
		return err
	}
	// Stead's system prompt reaches agy only as this append.
	var agent struct {
		Capabilities struct {
			Meta struct {
				Antigravity struct {
					SystemPrompt struct {
						Append bool `json:"append"`
					} `json:"systemPrompt"`
				} `json:"antigravity"`
			} `json:"_meta"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(raw, &agent) != nil || !agent.Capabilities.Meta.Antigravity.SystemPrompt.Append {
		return errors.New("provider failed (agy_protocol): agy does not offer a system prompt append")
	}
	params := map[string]any{"cwd": p.cmd.Dir, "mcpServers": []any{}}
	if p.config.system != "" {
		params["_meta"] = map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]string{"append": p.config.system}}}
	}
	if resume != "" {
		params["sessionId"] = resume
		if _, err = p.call(ctx, "session/resume", params); err != nil {
			if ctx.Err() != nil {
				return err
			}
			return errAgyResume
		}
		p.session, p.resumed = resume, true
	} else {
		if raw, err = p.call(ctx, "session/new", params); err != nil {
			return err
		}
		var session struct {
			SessionID string `json:"sessionId"`
			Models    struct {
				Available json.RawMessage `json:"availableModels"`
			} `json:"models"`
		}
		if json.Unmarshal(raw, &session) != nil || session.SessionID == "" {
			return errors.New("provider failed (agy_protocol): agy returned no session")
		}
		p.session, p.models = session.SessionID, session.Models.Available
	}
	if p.config.model == "" {
		return nil
	}
	// A resumed session does not keep its model and thinking level reliably.
	options := [][2]string{{"model", p.config.model}}
	if p.config.thinking != "" {
		options = append(options, [2]string{"thought_level", p.config.thinking})
	}
	for _, o := range options {
		if _, err = p.call(ctx, "session/set_config_option", map[string]any{"sessionId": p.session, "configId": o[0], "value": o[1]}); err != nil {
			return err
		}
	}
	if p.config.toolsDisabled {
		return nil
	}
	// agy fixes the agent's tools when a turn starts; prompting before the MCP
	// server listed its tools would run the turn without python_repl.
	select {
	case <-p.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.exited:
		return errors.New("provider failed (agy_exited): agy exited during startup")
	case <-time.After(30 * time.Second):
		return errors.New("provider failed (agy_mcp_unavailable): agy did not load the python_repl MCP server")
	}
}

// reject answers an agy request Stead does not serve.
func (p *agyProc) reject(msg acpMessage) {
	if msg.Method == "session/request_permission" {
		_ = p.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": permissionOption(msg.Params, "reject_once")}}})
		return
	}
	_ = p.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32601, "message": "method not supported by Stead"}})
}

func permissionOption(params json.RawMessage, kind string) string {
	var req struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(params, &req)
	for _, o := range req.Options {
		if o.Kind == kind {
			return o.OptionID
		}
	}
	return ""
}

type agyUsage struct {
	Input      *int64 `json:"inputTokens"`
	Output     *int64 `json:"outputTokens"`
	CacheRead  *int64 `json:"cachedReadTokens"`
	CacheWrite *int64 `json:"cachedWriteTokens"`
	Total      *int64 `json:"totalTokens"`
}

// step runs until agy calls python_repl or the prompt turn ends. The caller
// stops the process on cancellation.
func (p *agyProc) step(ctx context.Context) (Result, error) {
	var text strings.Builder
	for {
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case call := <-p.calls:
			if p.config.toolsDisabled {
				return Result{}, errors.New("provider returned tools when disabled")
			}
			p.pending = &call
			arguments, _ := json.Marshal(map[string]string{"code": call.code})
			// agy reports usage once per prompt turn, on the step that ends it.
			return Result{Text: text.String(), ToolCalls: []ToolCall{{ID: call.id, Name: "python_repl", Arguments: arguments}}, Usage: &Usage{}}, nil
		case line, ok := <-p.lines:
			if !ok {
				return Result{}, errors.New("provider failed (agy_exited): agy exited unexpectedly")
			}
			var msg acpMessage
			if json.Unmarshal(line, &msg) != nil {
				return Result{}, errors.New("provider failed (agy_protocol): agy wrote malformed JSON-RPC")
			}
			switch {
			case msg.Method == "session/update":
				var update struct {
					Update struct {
						Kind    string `json:"sessionUpdate"`
						Content struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
					} `json:"update"`
				}
				_ = json.Unmarshal(msg.Params, &update)
				if update.Update.Kind == "agent_message_chunk" && update.Update.Content.Type == "text" {
					text.WriteString(update.Update.Content.Text)
				}
			case msg.Method == "session/request_permission":
				var req struct {
					ToolCall struct {
						Name string `json:"name"`
					} `json:"toolCall"`
				}
				_ = json.Unmarshal(msg.Params, &req)
				if req.ToolCall.Name != agyToolName || p.config.toolsDisabled {
					p.reject(msg)
					continue
				}
				if err := p.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": permissionOption(msg.Params, "allow_once")}}}); err != nil {
					return Result{}, err
				}
			case msg.Method != "" && len(msg.ID) > 0:
				p.reject(msg)
			case msg.Method == "" && string(msg.ID) == fmt.Sprint(p.promptID):
				p.promptID = 0
				if msg.Error != nil {
					return Result{}, acpFailure("session/prompt", msg.Error)
				}
				var turn struct {
					StopReason string    `json:"stopReason"`
					Usage      *agyUsage `json:"usage"`
				}
				if json.Unmarshal(msg.Result, &turn) != nil {
					return Result{}, errors.New("provider failed (agy_protocol): malformed prompt result")
				}
				if turn.StopReason == "refusal" {
					return Result{}, providerRefusal("")
				}
				if turn.StopReason != "end_turn" {
					code, known := agyStops[turn.StopReason]
					if !known {
						code = "agy_stopped"
					}
					return Result{}, fmt.Errorf("provider failed (%s): agy ended the turn without an answer", code)
				}
				result := Result{Text: text.String(), ToolCalls: []ToolCall{}}
				// ACP reports usage per prompt turn: all of agy's model calls since the user input.
				if u := turn.Usage; u != nil && u.Input != nil && u.Output != nil && u.CacheRead != nil && u.CacheWrite != nil && u.Total != nil {
					result.Usage = &Usage{Input: *u.Input, Output: *u.Output, CacheRead: *u.CacheRead, CacheWrite: *u.CacheWrite, TotalTokens: *u.Total}
				}
				return result, nil
			}
		}
	}
}

// prompt starts a turn with the given content blocks.
func (p *agyProc) prompt(blocks []any) error {
	id, err := p.request("session/prompt", map[string]any{"sessionId": p.session, "prompt": blocks})
	p.promptID = id
	return err
}

func agyImages(raw json.RawMessage) []claudeImage {
	var images []claudeImage
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &images)
	}
	return images
}

// agyInput renders user rows as ACP prompt blocks.
func agyInput(rows []Message) []any {
	var blocks []any
	for _, row := range rows {
		if row.Text != "" {
			blocks = append(blocks, map[string]string{"type": "text", "text": row.Text})
		}
		for _, img := range agyImages(row.Images) {
			blocks = append(blocks, map[string]string{"type": "image", "mimeType": img.MimeType, "data": img.Data})
		}
	}
	return blocks
}

// agyRow renders one history row of the transcript.
func agyRow(row Message) string {
	images := ""
	if n := len(agyImages(row.Images)); n > 0 {
		images = fmt.Sprintf("\n[%d image(s) not replayed]", n)
	}
	switch {
	case row.Role == "assistant" && row.ToolCallID != "":
		var args struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(row.Arguments), &args)
		return fmt.Sprintf("\n<tool_call id=%q name=%q>\n%s\n</tool_call>\n", row.ToolCallID, row.ToolName, args.Code)
	case row.Role == "tool":
		return fmt.Sprintf("\n<tool_result id=%q>\n%s%s\n</tool_result>\n", row.ToolCallID, row.Text, images)
	case row.Text != "" || images != "":
		return fmt.Sprintf("\n<%s>\n%s%s\n</%s>\n", row.Role, row.Text, images, row.Role)
	}
	return ""
}

const (
	agyTranscriptHead = "[Stead transcript: the earlier part of this conversation, replayed as plain text because this session has not seen it. Tool calls in it already ran; do not repeat them.]\n"
	agyTranscriptTail = "\n[End of transcript.]\n"
)

// agyTranscript renders history agy has not seen as labeled plain text (agy
// cannot import Stead's rows into a session; it gets them only when no agy
// session of the conversation can be resumed) in at most limit bytes where possible. The first
// user row and the newest row, with the tool calls its results answer, always
// stay; the oldest other rows are replaced by a note, and a cut never leaves a
// tool result without its call.
func agyTranscript(rows []Message, limit int) string {
	parts := make([]string, len(rows))
	size := len(agyTranscriptHead) + len(agyTranscriptTail)
	for i, row := range rows {
		parts[i] = agyRow(row)
		size += len(parts[i])
	}
	first := slices.IndexFunc(rows, func(m Message) bool { return m.Role == "user" })
	call := func(i int) bool { return rows[i].Role == "tool" || rows[i].ToolCallID != "" }
	tail := len(rows) - 1
	for tail > 0 && call(tail) && call(tail-1) {
		tail--
	}
	var candidates []int
	for i := 0; i < tail; i++ {
		if i != first {
			candidates = append(candidates, i)
		}
	}
	dropped := 0
	for dropped < len(candidates) && (size > limit || rows[candidates[dropped]].Role == "tool" && dropped > 0) {
		size -= len(parts[candidates[dropped]])
		dropped++
	}
	omit := map[int]bool{}
	for _, i := range candidates[:dropped] {
		omit[i] = true
	}
	var b strings.Builder
	b.WriteString(agyTranscriptHead)
	noted := false
	for i, part := range parts {
		if !omit[i] {
			b.WriteString(part)
		} else if !noted {
			fmt.Fprintf(&b, "\n[%d earlier rows omitted to fit the context window.]\n", dropped)
			noted = true
		}
	}
	b.WriteString(agyTranscriptTail)
	return b.String()
}

// freshInput is the first prompt of a new session: the transcript of all rows
// before the trailing user rows, bounded so that it and those rows take at
// most limit bytes where possible, then those rows.
func freshInput(rows []Message, limit int) []any {
	n := len(rows)
	for n > 0 && rows[n-1].Role == "user" {
		n--
	}
	tail := agyInput(rows[n:])
	if n == len(rows) {
		tail = []any{map[string]string{"type": "text", "text": "Continue from the end of the transcript."}}
	}
	if n == 0 {
		return tail
	}
	for _, block := range tail {
		limit -= len(block.(map[string]string)["text"])
	}
	return append([]any{map[string]string{"type": "text", "text": agyTranscript(rows[:n], limit)}}, tail...)
}

func encodeRows(rows []Message) [][]byte {
	out := make([][]byte, len(rows))
	for i, row := range rows {
		row.ProviderData = nil
		out[i], _ = json.Marshal(row)
	}
	return out
}

// resume checks that rows extend what the process has seen by exactly the
// recorded step: its assistant row, then either the pending call and its
// result, or new user rows after a finished turn. It returns the result row or
// the user rows. A request without the step's rows discarded it.
func (p *agyProc) resume(rows []Message, cfg agyConfig) (*Message, []Message, bool) {
	// agy's open turn keeps its system prompt; a change (a memory write by the
	// call, say) applies from the next turn on.
	if p.pending != nil {
		cfg.system = p.config.system
	}
	if cfg != p.config || p.pending != nil && time.Since(p.pending.since) > agyToolDeadline || len(rows) <= len(p.seen)+1 {
		return nil, nil, false
	}
	for i, encoded := range encodeRows(rows[:len(p.seen)]) {
		if string(encoded) != string(p.seen[i]) {
			return nil, nil, false
		}
	}
	if step := rows[len(p.seen)]; step.Role != "assistant" || step.ToolCallID != "" || step.Text != p.last.Text {
		return nil, nil, false
	}
	rest := rows[len(p.seen)+1:]
	if p.pending != nil {
		call := p.last.ToolCalls[0]
		if len(rest) != 2 || rest[0].Role != "assistant" || rest[0].ToolCallID != call.ID || rest[0].ToolName != call.Name || rest[0].Arguments != string(call.Arguments) ||
			rest[1].Role != "tool" || rest[1].ToolCallID != call.ID {
			return nil, nil, false
		}
		return &rest[1], nil, true
	}
	if slices.ContainsFunc(rest, func(m Message) bool { return m.Role != "user" }) {
		return nil, nil, false
	}
	return nil, rest, true
}

func (a *Agy) Complete(ctx context.Context, req Request) (Result, error) {
	if req.Purpose == "summary" {
		return Result{}, errors.New("provider failed (agy_summary_unsupported): Stead does not compact agy conversations; agy compacts its own session")
	}
	if req.Purpose != "" {
		return Result{}, errors.New("purpose must be summary with tools disabled, or omitted")
	}
	if err := a.ValidateModel(ctx, req.Provider, req.Model, req.Thinking); err != nil {
		return Result{}, err
	}
	if len(req.Messages) == 0 {
		return Result{}, errors.New("provider failed (invalid_request): empty history")
	}
	cfg := agyConfig{system: req.System, model: req.Model, thinking: req.Thinking, toolsDisabled: req.ToolsDisabled}
	window := req.ContextWindow
	for _, m := range a.Models() {
		if m.ID == req.Model && window == 0 {
			window = m.ContextWindow
		}
	}
	var p *agyProc
	var toolResult *Message
	var input []Message
	if req.Conversation != "" {
		unlock, err := a.conversations.lock(ctx, req.Conversation)
		if err != nil {
			return Result{}, err
		}
		defer unlock()
		if p = a.take(req.Conversation); p != nil {
			var ok bool
			if toolResult, input, ok = p.resume(req.Messages, cfg); !ok {
				p.reap()
				p = nil
			}
		} else if err = a.conversations.evicted(ctx, req.Conversation); err != nil {
			return Result{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		if p != nil {
			p.reap()
		}
		return Result{}, err
	}
	var err error
	dir := ""
	var record store.CLISession
	if req.Conversation != "" && a.Sessions != nil {
		dir = filepath.Join(a.Home, req.Conversation)
		var found bool
		if record, found, err = a.Sessions.CLISession(ctx, req.Conversation, AgyProvider); err == nil && found {
			// A step that fails or is interrupted leaves the session unknown.
			err = a.Sessions.DeleteCLISession(ctx, req.Conversation, AgyProvider)
		}
		if err != nil {
			if p != nil {
				p.reap()
			}
			return Result{}, err
		}
	}
	delivered := false
	if p != nil && toolResult != nil {
		content := []any{map[string]string{"type": "text", "text": toolResult.Text}}
		for _, img := range agyImages(toolResult.Images) {
			content = append(content, map[string]string{"type": "image", "data": img.Data, "mimeType": img.MimeType})
		}
		if !a.enter(p) {
			p.reap()
			return Result{}, errors.New("provider failed (agy_closed): the agy provider is shut down")
		}
		// Stopping the process closes the MCP connection, which ends a stalled write.
		stopped := context.AfterFunc(ctx, p.stop)
		err = p.pending.reply(map[string]any{"content": content})
		if !stopped() && err == nil {
			err = ctx.Err()
		}
		a.leave(p)
		if err != nil {
			p.reap()
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			// agy closed the call; the result goes to a fresh session's transcript.
			p, err = nil, nil
		} else {
			p.pending, delivered = nil, true
		}
	}
	fresh := p == nil
	if fresh {
		resume := ""
		if rest, ok := agyResumable(record, req.Messages, cfg); ok {
			resume, input = record.SessionID, rest
		}
		p, err = a.start(ctx, cfg, dir, resume)
		if errors.Is(err, errAgyResume) {
			// Whatever failed (an unknown session, an agy update that cannot
			// read it, an exit), a new process starts a new session that replays.
			p, err = a.start(ctx, cfg, dir, "")
		}
		if err != nil {
			return Result{}, err
		}
		fresh = !p.resumed
	}
	if !a.enter(p) {
		p.reap()
		return Result{}, errors.New("provider failed (agy_closed): the agy provider is shut down")
	}
	stopped := context.AfterFunc(ctx, p.stop)
	switch {
	case fresh:
		// A replayed transcript takes at most about half of the window (one token per byte, as Stead estimates).
		err = p.prompt(freshInput(req.Messages, window/2))
	case !delivered:
		err = p.prompt(agyInput(input))
	}
	var result Result
	if err == nil {
		result, err = p.step(ctx)
	}
	if !stopped() && err == nil {
		err = ctx.Err()
	}
	a.leave(p)
	if err != nil || req.Conversation == "" {
		p.reap()
		return result, err
	}
	p.seen, p.last = encodeRows(req.Messages), result
	p.used = time.Now()
	if dir != "" {
		// The record is a cache: a failed write costs a replay. agy's session
		// lives in the Stead home, so a backup restores it with the record.
		_ = a.Sessions.PutCLISession(ctx, store.CLISession{Conversation: req.Conversation, Provider: AgyProvider, SessionID: p.session,
			SeenCount: len(p.seen), SeenHash: agySeenHash(cfg, p.seen, result.Text)})
	}
	a.park(ctx, req.Conversation, p)
	return result, nil
}

// agySeenHash covers the rows a session has seen, the text of its last answer
// and the agent file, which agy fixed when it created the session.
func agySeenHash(cfg agyConfig, seen [][]byte, answer string) string {
	return seenHash(append(append([][]byte{[]byte(agyAgent(cfg))}, seen...), []byte(answer))...)
}

// agyResumable returns the new user rows when rows are what the recorded
// session has seen, its answer, and then only user rows. A tool result is not
// resumed: the call it answers was lost with its process.
func agyResumable(record store.CLISession, rows []Message, cfg agyConfig) ([]Message, bool) {
	n := record.SeenCount
	if record.SessionID == "" || n+1 >= len(rows) || rows[n].Role != "assistant" || rows[n].ToolCallID != "" {
		return nil, false
	}
	rest := rows[n+1:]
	if agySeenHash(cfg, encodeRows(rows[:n]), rows[n].Text) != record.SeenHash || slices.ContainsFunc(rest, func(m Message) bool { return m.Role != "user" }) {
		return nil, false
	}
	return rest, true
}

// enter registers an in-flight process so Close can stop it.
func (a *Agy) enter(p *agyProc) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	if a.active == nil {
		a.active = map[*agyProc]bool{}
	}
	a.active[p] = true
	return true
}

func (a *Agy) leave(p *agyProc) {
	a.mu.Lock()
	delete(a.active, p)
	a.mu.Unlock()
}

func (a *Agy) take(conversation string) *agyProc {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.parked[conversation]
	if p != nil {
		a.unparkLocked(conversation)
	}
	return p
}

// unparkLocked removes the conversation's process from the parked set and
// cancels its retirement; a.mu is held.
func (a *Agy) unparkLocked(conversation string) {
	p := a.parked[conversation]
	delete(a.parked, conversation)
	p.parking = 0
	if p.disarm != nil {
		p.disarm()
		p.disarm = nil
	}
}

// evictLocked unparks the conversation's process and returns its reap, which
// ends the conversation's exiting mark; a.mu is held.
func (a *Agy) evictLocked(conversation string) func() {
	p := a.parked[conversation]
	a.unparkLocked(conversation)
	done := a.conversations.evicting(conversation)
	return func() { p.reap(); done() }
}

// retire reaps p if it is still parked under token for the conversation.
func (a *Agy) retire(conversation string, p *agyProc, token uint64) {
	a.mu.Lock()
	var reap func()
	if a.parked[conversation] == p && p.parking == token {
		reap = a.evictLocked(conversation)
	}
	a.mu.Unlock()
	if reap != nil {
		reap()
	}
}

// park keeps p for the conversation, evicting the least recently used process
// beyond MaxParked. A process holding a call keeps agy's prompt turn open: it
// is retired when the run that owns the call ends, or when agy would abandon
// the call, unless the next step takes it first. Publishing and arming happen
// under one lock, and the parking token fences a retirement armed for an
// earlier parking of the same process.
func (a *Agy) park(ctx context.Context, conversation string, p *agyProc) {
	limit := a.MaxParked
	if limit == 0 {
		limit = 4
	}
	var evicted []func()
	a.mu.Lock()
	if a.closed {
		evicted = append(evicted, p.reap)
	} else {
		if a.parked == nil {
			a.parked = map[string]*agyProc{}
		}
		a.parkSeq++
		token := a.parkSeq
		a.parked[conversation], p.parking = p, token
		if p.pending != nil {
			retire := func() { a.retire(conversation, p, token) }
			stopRun := context.AfterFunc(ctx, retire)
			timer := time.AfterFunc(time.Until(p.pending.since.Add(agyToolDeadline)), retire)
			p.disarm = func() { stopRun(); timer.Stop() }
		}
		for len(a.parked) > limit {
			oldest := ""
			for key, q := range a.parked {
				if oldest == "" || q.used.Before(a.parked[oldest].used) {
					oldest = key
				}
			}
			evicted = append(evicted, a.evictLocked(oldest))
		}
	}
	a.mu.Unlock()
	reapAll(evicted)
}

// EvictIdle reaps parked processes unused for IdleTimeout (default 10 minutes).
func (a *Agy) EvictIdle() {
	timeout := a.IdleTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	var evicted []func()
	a.mu.Lock()
	for key, p := range a.parked {
		if time.Since(p.used) >= timeout {
			evicted = append(evicted, a.evictLocked(key))
		}
	}
	a.mu.Unlock()
	reapAll(evicted)
}

// Close reaps every parked process, stops in-flight ones (their steps fail
// and reap them) and stops parking.
func (a *Agy) Close() {
	a.mu.Lock()
	a.closed = true
	var evicted []func()
	for key := range a.parked {
		evicted = append(evicted, a.evictLocked(key))
	}
	for p := range a.active {
		p.stop()
	}
	a.mu.Unlock()
	reapAll(evicted)
}

// RemoveDeleted deletes the data dir of every conversation that no longer
// exists, unless a process of it still runs.
func (a *Agy) RemoveDeleted(ctx context.Context) error {
	if a.Sessions == nil {
		return nil
	}
	parked := func(conversation string) bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.parked[conversation] != nil
	}
	return a.conversations.removeDeleted(ctx, a.Sessions, AgyProvider, a.Home, parked, nil)
}

const agyOwnerFile = "owner.pid"

// SweepStale removes work dirs that a crashed Stead left behind: those whose
// owner process is gone, or without an owner record and older than IdleTimeout.
func (a *Agy) SweepStale() {
	timeout := a.IdleTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), "stead-agy-*"))
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, agyOwnerFile))
		if err == nil {
			if pid, err := strconv.Atoi(string(data)); err == nil && pid > 0 && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				continue
			}
		} else if info, err := os.Stat(dir); err != nil || time.Since(info.ModTime()) < timeout {
			continue
		}
		os.RemoveAll(dir)
	}
}

// AgyMCPRelay connects agy's MCP stdio to the provider's socket.
func AgyMCPRelay(socket string, stdin io.Reader, stdout io.Writer) error {
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, stdin)
		conn.Close()
	}()
	_, err = io.Copy(stdout, conn)
	return err
}
