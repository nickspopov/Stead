package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/nickspopov/stead/internal/store"
)

const (
	// ClaudeCLIProvider routes requests to the owner's official, logged-in claude CLI.
	ClaudeCLIProvider = "claude-cli"
	// ClaudeCLITestedVersion is the CLI version whose stream-json history replay
	// (shouldQuery:false frames, assistant frames, SDK MCP, can_use_tool) and
	// native session resume were verified, the api_error fields, the retry with
	// an empty message and a message beside a tool result. These are not
	// documented CLI interfaces. With another version, also check that
	// PostToolBatch still holds the next model request, and add new tools that
	// work outside their call to selfRunning.
	ClaudeCLITestedVersion = "2.1.355"
	claudeToolName         = "mcp__stead__python_repl"
	claudeAPI              = "claude-cli-stream-json"
)

var claudeCLIModels = []Model{
	{Provider: ClaudeCLIProvider, ID: "opus", Name: "Claude Opus (claude CLI alias)", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true},
	{Provider: ClaudeCLIProvider, ID: "sonnet", Name: "Claude Sonnet (claude CLI alias)", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true},
	{Provider: ClaudeCLIProvider, ID: "haiku", Name: "Claude Haiku (claude CLI alias)", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true},
	{Provider: ClaudeCLIProvider, ID: "fable", Name: "Claude Fable (claude CLI alias)", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true},
}

// The CLI's --effort choices, lowest first. Unsupported Stead levels fail instead of being clamped.
var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// ThinkingLevels lists the thinking levels a model accepts, lowest first, or
// nil when only the provider bridge knows them.
func ThinkingLevels(m Model) []string {
	if m.Provider == ClaudeCLIProvider {
		return slices.Clone(claudeEfforts)
	}
	return m.ThinkingLevels
}

// ToolDescription describes python_repl to every provider; provider/core.mjs
// carries the same text for the Node bridge.
const ToolDescription = "Execute Python code in the persistent Python REPL on the owner's local host; top-level await works. Preloaded names:\n- bash(command) starts a fresh bash process per call and returns a handle immediately. Use bash(\"\"\"...\"\"\") with f-strings, not subprocess/os.system: those block the kernel and hide processes from the host. os.chdir and os.environ changes in the kernel apply to later calls. bash(..., persistent=True) only for jobs that must survive restart.\n- await of a handle waits at most 10 seconds by default (yield_after= up to 15) and returns running/exit_code/output/handle; a command still running keeps running.\n- A later [bash-done] host event carries status and exit_code, not output: read that with the handle or stead.call(\"shell.output\", id=...). It does not come when your cell already saw the command finish, or after kill or Stop.\n- edit(path=..., old_str=..., new_str=...) synchronously replaces one exact, unique match in a file; read the file first.\n- attach_image(*paths) shows local images to you.\n- stead.artifacts.publish(path=path) shows a local image or video to the owner next to this step in Desktop, not a chat message.\n- With openai-codex/gpt-6.3-astra, stead.video.view(path=..., upload=True) shows frames and audio of an MP4 and uploads it to OpenAI, so use it only for a video the owner selected; stead.audio.attach(path=...) attaches a WAV.\n- stead: stead.discover(query), stead.describe(method), stead.call(method, **args). await stead.acall(method, **args) or stead.a.<namespace>.<method>(...) run independent calls with asyncio.gather, never dependent mutations. help(stead) lists the namespace shortcuts and positional arguments."

var claudeTool = map[string]any{
	"name":        "python_repl",
	"description": ToolDescription,
	"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"code": map[string]string{"type": "string"}}, "required": []string{"code"}, "additionalProperties": false},
}

// ClaudeCLI runs the claude CLI with python_repl declared through an
// in-process SDK MCP server. One Complete is one model response. A response
// that calls tools ends with the CLI's tool permission unanswered; for a
// request with a Conversation the process stays parked, and the next step
// allows the call and serves Stead's recorded result, so the CLI's incremental
// prompt cache survives. With Sessions, each conversation also keeps a native
// CLI session in its own directory under Home, which a new process resumes
// after the parked one is gone. Without a Conversation, or when the history
// diverges from what the session has seen, a new session replays the history.
type ClaudeCLI struct {
	Command string
	Env     []string
	// ConfigDir is the CLI's CLAUDE_CONFIG_DIR; empty keeps the one of Env.
	ConfigDir string
	// MaxParked bounds parked processes (default 4); IdleTimeout reaps them (default 10 minutes).
	MaxParked   int
	IdleTimeout time.Duration
	// Home holds one working directory per conversation; Sessions records
	// their native sessions and the context windows the CLI reported.
	Home     string
	Sessions *store.Store

	conversations cliConversations

	mu      sync.Mutex
	parked  map[string]*claudeProc
	closed  bool
	windows map[string]int
	ending  sync.WaitGroup // see endWithRun
}

// ClaudeCLIEnvironment selects the variables the CLI needs to find its own
// login. Provider API keys and backend overrides are never passed.
func ClaudeCLIEnvironment(environ []string) []string {
	return cliEnvironment(environ, "PATH", "HOME", "USER", "LOGNAME", "LANG", "TMPDIR", "SSL_CERT_FILE", "CLAUDE_CONFIG_DIR")
}

func cliEnvironment(environ []string, allowed ...string) []string {
	var env []string
	seen := map[string]bool{}
	for _, v := range environ {
		key, _, _ := strings.Cut(v, "=")
		if slices.Contains(allowed, key) {
			env = append(env, v)
			seen[key] = true
		}
	}
	// CLIs report logged out without USER (for example under launchd).
	if !seen["USER"] {
		if u, err := user.Current(); err == nil {
			env = append(env, "USER="+u.Username, "LOGNAME="+u.Username)
		}
	}
	return env
}

func (c *ClaudeCLI) environment() []string {
	env := slices.Clone(c.Env)
	if c.ConfigDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+c.ConfigDir) // the last value wins
	}
	return env
}

// LoginHint tells the owner how to log in to the account of this CLI.
func (c *ClaudeCLI) LoginHint() string {
	if c.ConfigDir != "" {
		return "run claude auth login with CLAUDE_CONFIG_DIR set to the claudeConfigDir of the agent's config.json"
	}
	return "run claude auth login"
}

// ClaudeCLIStatus is local readiness from the CLI itself; it makes no model request.
type ClaudeCLIStatus struct {
	Version          string `json:"version"`
	Tested           bool   `json:"tested"`
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod,omitempty"`
	SubscriptionType string `json:"subscriptionType,omitempty"`
}

func (c *ClaudeCLI) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Command, args...)
	cmd.Env = c.environment()
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("provider failed (claude_cli_missing): claude CLI is not installed or not on PATH")
	}
	return out, err
}

func (c *ClaudeCLI) Status(ctx context.Context) (ClaudeCLIStatus, error) {
	out, err := c.output(ctx, "--version")
	if err != nil {
		return ClaudeCLIStatus{}, fmt.Errorf("claude --version: %w", err)
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	status := ClaudeCLIStatus{Version: version, Tested: version == ClaudeCLITestedVersion}
	// auth status may exit nonzero when logged out; its JSON is the answer.
	out, err = c.output(ctx, "auth", "status")
	var auth struct {
		LoggedIn         bool   `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		SubscriptionType string `json:"subscriptionType"`
	}
	if json.Unmarshal(out, &auth) != nil {
		if err == nil {
			err = errors.New("unreadable output")
		}
		return status, fmt.Errorf("claude auth status: %w", err)
	}
	status.LoggedIn, status.AuthMethod, status.SubscriptionType = auth.LoggedIn, auth.AuthMethod, auth.SubscriptionType
	return status, nil
}

const claudeWindowsKey = "provider/claude-cli/context-windows"

// Models lists the aliases with the context window the CLI last reported for
// each, and 200000 until it has reported one.
func (c *ClaudeCLI) Models() []Model {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.windows == nil {
		c.windows = map[string]int{}
		if c.Sessions != nil {
			if raw, err := c.Sessions.GetState(context.Background(), claudeWindowsKey); err == nil && raw != nil {
				_ = json.Unmarshal(raw, &c.windows)
			}
		}
	}
	models := slices.Clone(claudeCLIModels)
	for i := range models {
		if w := c.windows[models[i].ID]; w > 0 {
			models[i].ContextWindow = w
		}
	}
	return models
}

// learnWindow keeps the window the CLI reported for model. It is a cache: a
// failed write leaves 200000 after a restart until the CLI reports again.
func (c *ClaudeCLI) learnWindow(ctx context.Context, model string, window int) {
	c.Models()
	c.mu.Lock()
	defer c.mu.Unlock()
	if window == 0 || c.windows[model] == window {
		return
	}
	c.windows[model] = window
	if c.Sessions != nil {
		data, _ := json.Marshal(c.windows)
		_ = c.Sessions.PutState(ctx, claudeWindowsKey, data)
	}
}

func (c *ClaudeCLI) ValidateModel(_ context.Context, provider, model, thinking string) error {
	if provider != ClaudeCLIProvider || !slices.ContainsFunc(claudeCLIModels, func(m Model) bool { return m.ID == model }) {
		return errors.New("provider failed (unknown_model): model is not in the claude-cli catalog")
	}
	if thinking != "" && !slices.Contains(claudeEfforts, thinking) {
		return errors.New("provider failed (unsupported_thinking): claude-cli supports low, medium, high, xhigh, max")
	}
	return nil
}

func (c *ClaudeCLI) ValidateAuthorization(ctx context.Context, provider, model, thinking string) error {
	if err := c.ValidateModel(ctx, provider, model, thinking); err != nil {
		return err
	}
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if !status.LoggedIn {
		return errors.New("provider failed (claude_cli_logged_out): " + c.LoginHint())
	}
	return nil
}

type claudeFrame struct {
	Type            string        `json:"type"`
	UUID            string        `json:"uuid,omitempty"`
	Message         claudeMessage `json:"message"`
	ParentToolUseID *string       `json:"parent_tool_use_id"`
	SessionID       string        `json:"session_id"`
	ShouldQuery     *bool         `json:"shouldQuery,omitempty"`
}

type claudeMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

var claudeWireID = regexp.MustCompile(`[^A-Za-z0-9_-]`)

type claudeImage struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

func imageBlocks(raw json.RawMessage) ([]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var images []claudeImage
	if json.Unmarshal(raw, &images) != nil {
		return nil, errors.New("invalid image attachments")
	}
	blocks := []any{}
	for _, img := range images {
		if !slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/webp"}, img.MimeType) || img.Data == "" {
			return nil, errors.New("invalid image attachment")
		}
		blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": img.MimeType, "data": img.Data}})
	}
	return blocks, nil
}

func textAndImages(text string, images json.RawMessage) ([]any, error) {
	blocks := []any{}
	if text != "" {
		blocks = append(blocks, map[string]string{"type": "text", "text": text})
	}
	more, err := imageBlocks(images)
	return append(blocks, more...), err
}

// claudeNative is the providerData message: native Anthropic content blocks in
// the envelope shape the engine validates for every provider.
type claudeNative struct {
	Role              string            `json:"role"`
	Provider          string            `json:"provider"`
	Model             string            `json:"model"`
	API               string            `json:"api"`
	Content           []json.RawMessage `json:"content"`
	StopReason        string            `json:"stopReason"`
	NativeModel       string            `json:"nativeModel,omitempty"`
	ClaudeCodeVersion string            `json:"claudeCodeVersion,omitempty"`
}

// claudeHistory maps canonical Stead rows to Anthropic messages, using stored
// native content (thinking signatures included) for same-model assistant rows.
func claudeHistory(req Request) ([]claudeMessage, error) {
	invalid := errors.New("provider failed (invalid_request): invalid completion request or history")
	type nativeRow struct {
		blocks []any
		calls  []string
	}
	native := map[int]nativeRow{}
	represented := map[string]string{}
	for i, row := range req.Messages {
		if len(row.ProviderData) == 0 {
			continue
		}
		var envelope struct {
			Version  int          `json:"version"`
			Provider string       `json:"provider"`
			Model    string       `json:"model"`
			Message  claudeNative `json:"message"`
		}
		if row.Role != "assistant" || json.Unmarshal(row.ProviderData, &envelope) != nil || envelope.Version != 1 ||
			envelope.Provider != req.Provider || envelope.Model != req.Model || envelope.Message.API != claudeAPI {
			return nil, invalid
		}
		var n nativeRow
		for _, raw := range envelope.Message.Content {
			var block struct {
				Type  string `json:"type"`
				ID    string `json:"id"`
				Input struct {
					Code string `json:"code"`
				} `json:"input"`
			}
			if json.Unmarshal(raw, &block) != nil {
				return nil, invalid
			}
			if block.Type == "tool_use" {
				if _, dup := represented[block.ID]; dup || block.ID == "" {
					return nil, invalid
				}
				represented[block.ID] = block.Input.Code
				n.calls = append(n.calls, block.ID)
			}
			n.blocks = append(n.blocks, raw)
		}
		native[i] = n
	}
	var messages []claudeMessage
	add := func(role string, blocks ...any) {
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content = append(messages[n-1].Content, blocks...)
			return
		}
		messages = append(messages, claudeMessage{Role: role, Content: blocks})
	}
	pending, seen := map[string]bool{}, map[string]bool{}
	canonical := false // inside a canonical assistant message whose calls may still follow
	for i, row := range req.Messages {
		n, isNative := native[i]
		code, isRepresented := represented[row.ToolCallID]
		switch {
		case isNative:
			if len(pending) > 0 {
				return nil, invalid
			}
			for _, id := range n.calls {
				seen[id], pending[id] = true, true
			}
			add("assistant", n.blocks...)
			canonical = false
		case row.Role == "assistant" && row.ToolCallID != "" && isRepresented:
			var args struct {
				Code *string `json:"code"`
			}
			if row.ToolName != "python_repl" || json.Unmarshal([]byte(row.Arguments), &args) != nil || args.Code == nil || *args.Code != code {
				return nil, invalid
			}
		case row.Role == "assistant":
			if !canonical && len(pending) > 0 {
				return nil, invalid
			}
			canonical = true
			var blocks []any
			if row.Text != "" {
				blocks = append(blocks, map[string]string{"type": "text", "text": row.Text})
			}
			if row.ToolCallID != "" {
				dec := json.NewDecoder(strings.NewReader(row.Arguments))
				dec.DisallowUnknownFields()
				var args struct {
					Code *string `json:"code"`
				}
				if row.ToolName != "python_repl" || dec.Decode(&args) != nil || args.Code == nil || seen[row.ToolCallID] {
					return nil, invalid
				}
				seen[row.ToolCallID], pending[row.ToolCallID] = true, true
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": claudeWireID.ReplaceAllString(row.ToolCallID, "_"), "name": claudeToolName, "input": map[string]string{"code": *args.Code}})
			} else if row.ToolName != "" || row.Arguments != "" {
				return nil, invalid
			}
			if len(blocks) > 0 {
				add("assistant", blocks...)
			}
		case row.Role == "tool":
			canonical = false
			if !pending[row.ToolCallID] || row.ToolName != "python_repl" {
				return nil, invalid
			}
			delete(pending, row.ToolCallID)
			var content any = row.Text
			if len(row.Images) > 0 && string(row.Images) != "null" {
				blocks, err := textAndImages(row.Text, row.Images)
				if err != nil {
					return nil, invalid
				}
				content = blocks
			}
			add("user", map[string]any{"type": "tool_result", "tool_use_id": claudeWireID.ReplaceAllString(row.ToolCallID, "_"), "content": content})
		case row.Role == "user":
			canonical = false
			if len(pending) > 0 {
				return nil, invalid
			}
			blocks, err := textAndImages(row.Text, row.Images)
			if err != nil || len(blocks) == 0 {
				return nil, invalid
			}
			add("user", blocks...)
		default:
			return nil, invalid
		}
	}
	if len(pending) > 0 || len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		return nil, invalid
	}
	return messages, nil
}

type claudeUsage struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  *int64 `json:"cache_read_input_tokens"`
	CacheWrite *int64 `json:"cache_creation_input_tokens"`
}

type claudeEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	Status    string          `json:"status"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Message   json.RawMessage `json:"message"`
	Event     json.RawMessage `json:"event"`
	Error     string          `json:"error"`
	Version   string          `json:"claude_code_version"`
	Tools     []string        `json:"tools"`
	Response  json.RawMessage `json:"response"`
	// command_lifecycle: what became of the user message CommandUUID.
	CommandUUID string `json:"command_uuid"`
	State       string `json:"state"`
	// ParentToolUseID marks events of a subagent the CLI runs itself.
	ParentToolUseID string `json:"parent_tool_use_id"`
	claudeAPIError
	// result fields
	claudeStop
	IsError    bool `json:"is_error"`
	NumTurns   int  `json:"num_turns"`
	ModelUsage map[string]struct {
		ContextWindow int `json:"contextWindow"`
	} `json:"modelUsage"`
}

// claudeAPIError is what an assistant event with an error says about the
// failed model request, beside the CLI's own sentence.
type claudeAPIError struct {
	APIStatus int             `json:"api_error_status"`
	APIType   string          `json:"api_error_type"` // the API's class, such as overloaded_error
	APIError  string          `json:"api_error"`      // the CLI's class
	APIParams json.RawMessage `json:"api_error_params"`
}

// The names that a failure may take from the CLI, by field. Any other word is
// upstream text and is left out.
var (
	apiErrorTypes   = []string{"invalid_request_error", "authentication_error", "billing_error", "permission_error", "not_found_error", "request_too_large", "rate_limit_error", "timeout_error", "api_error", "overloaded_error"}
	claudeAPIErrors = []string{"prompt_too_long", "request_too_large", "usage_limit_reached", "connection_failed", "unexpected_response"}
	claudeErrors    = []string{"authentication_failed", "oauth_org_not_allowed", "billing_error", "rate_limit", "overloaded", "invalid_request", "model_not_found", "server_error", "max_output_tokens", "unknown"}
	claudeLimits    = []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet", "seven_day_overage_included", "overage"}
	connectionCodes = []string{"ECONNRESET", "ECONNREFUSED", "ECONNABORTED", "ETIMEDOUT", "EPIPE", "EAI_AGAIN", "ENOTFOUND", "EHOSTDOWN", "EHOSTUNREACH", "ENETDOWN", "ENETUNREACH"}
	claudeEnds      = []string{"success", "error_during_execution", "error_max_turns", "error_max_budget_usd", "error_max_structured_output_retries"}
	claudeStops     = []string{"end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "model_context_window_exceeded"}
)

// among returns name if it is one of known, else "other".
func among(known []string, name string) string {
	if slices.Contains(known, name) {
		return name
	}
	return "other"
}

// failure is the error of a failed model request in the bridge's form, so that
// its retry, limit, sign-in and overflow rules hold here too. kind is the
// event's error. After output of the model nothing is sent again.
func (e claudeAPIError) failure(kind string, output bool) error {
	var params struct {
		ConnectionCode string `json:"connection_code"`
		RateLimit      struct {
			Type     string `json:"rateLimitType"`
			ResetsAt int64  `json:"resetsAt"`
		} `json:"rate_limit_info"`
	}
	_ = json.Unmarshal(e.APIParams, &params)
	var details []string
	add := func(known []string, name string) {
		if slices.Contains(known, name) {
			details = append(details, name)
		}
	}
	code := "provider_failed"
	if e.APIError == "usage_limit_reached" {
		// Without its status 429, which stands for a passing limit.
		details = append(details, "usage limit")
		add(claudeLimits, params.RateLimit.Type)
		if at := params.RateLimit.ResetsAt; at > 0 {
			details = append(details, "resets "+time.Unix(at, 0).UTC().Format(time.RFC3339))
		}
	} else {
		if e.APIStatus > 0 {
			details = append(details, fmt.Sprintf("HTTP %d", e.APIStatus))
		}
		add(apiErrorTypes, e.APIType)
		switch {
		case output:
			code = "claude_cli_failed"
			add(claudeAPIErrors, e.APIError)
		case e.APIError == "prompt_too_long" || e.APIError == "request_too_large":
			details = append(details, "context_overflow")
		case e.APIError == "connection_failed":
			details = append(details, "Connection error")
			add(connectionCodes, params.ConnectionCode)
		default:
			add(claudeAPIErrors, e.APIError)
		}
		if len(details) == 0 {
			details = append(details, among(claudeErrors, kind))
		}
	}
	return &bridgeFailure{code: code, message: "The claude CLI's model request failed (" + strings.Join(details, ", ") + ")"}
}

// claudeHeld is a can_use_tool request left unanswered while Stead runs the call.
type claudeHeld struct {
	RequestID string
	Input     json.RawMessage
}

type claudeSession struct {
	ctx           context.Context
	stdin         io.Writer
	lines         <-chan []byte
	toolsDisabled bool
	messageID     string
	nativeModel   string
	version       string
	blocks        []json.RawMessage
	calls         []ToolCall
	held          map[string]claudeHeld
	results       map[string]any // tool_use id -> tool_result content still to serve through tools/call
	stopReason    string
	usage         *claudeUsage
	failure       error
	output        bool   // the model has begun to answer
	steer         string // uuid of an owner message that the next model request must have
	window        int
	offered       []string // tools the CLI has
	native        *NativeTools
	open          []*nativeCall // native calls of the last response, answered in this step
	natives       []*nativeCall // native calls of this response
	hooks         []claudeEvent // unanswered questions about natives
	batch         *claudeEvent  // unanswered question before the next model request
	unasked       bool          // the CLI has yet to ask it about the last response
	note          string        // host text for the model, sent with the answer to it
	rows          []Message     // rows recorded during this step
}

func (s *claudeSession) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err = s.stdin.Write(append(data, '\n')); err != nil {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		return fmt.Errorf("write claude CLI input: %w", err)
	}
	return nil
}

var errClaudeExited = errors.New("provider failed (claude_cli_exited): claude CLI exited without a result")

func (s *claudeSession) next() (claudeEvent, error) {
	if s.ctx.Err() != nil {
		return claudeEvent{}, s.ctx.Err()
	}
	select {
	case <-s.ctx.Done():
		return claudeEvent{}, s.ctx.Err()
	case line, ok := <-s.lines:
		if !ok {
			if s.ctx.Err() != nil {
				return claudeEvent{}, s.ctx.Err()
			}
			return claudeEvent{}, errClaudeExited
		}
		var ev claudeEvent
		if json.Unmarshal(line, &ev) != nil {
			return claudeEvent{}, errors.New("provider failed (claude_cli_protocol): claude CLI returned malformed stream-json")
		}
		return ev, s.initialized(ev)
	}
}

func (s *claudeSession) reply(requestID string, response any) error {
	return s.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": requestID, "response": response}})
}

func (s *claudeSession) allow(held claudeHeld) error {
	return s.reply(held.RequestID, map[string]any{"behavior": "allow", "updatedInput": held.Input})
}

// mcpContent converts a replayed tool_result content to an MCP tools/call result.
func mcpContent(content any) []any {
	blocks, ok := content.([]any)
	if !ok {
		return []any{map[string]string{"type": "text", "text": content.(string)}}
	}
	var out []any
	for _, block := range blocks {
		switch b := block.(type) {
		case map[string]string:
			out = append(out, b)
		case map[string]any:
			source := b["source"].(map[string]string)
			out = append(out, map[string]string{"type": "image", "data": source["data"], "mimeType": source["media_type"]})
		}
	}
	return out
}

// control answers CLI control requests: the SDK MCP server and tool permission.
// Permission for a call of the current response is held: Stead executes it and
// the next step allows it and serves the recorded result through tools/call.
func (s *claudeSession) control(ev claudeEvent) error {
	var req struct {
		Subtype   string          `json:"subtype"`
		ToolName  string          `json:"tool_name"`
		ToolUseID string          `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
		Message   struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
				Meta struct {
					ToolUseID string `json:"claudecode/toolUseId"`
				} `json:"_meta"`
			} `json:"params"`
		} `json:"message"`
	}
	if json.Unmarshal(ev.Request, &req) != nil {
		return errors.New("provider failed (claude_cli_protocol): malformed control request")
	}
	switch req.Subtype {
	case "mcp_message":
		var result any = map[string]any{}
		switch req.Message.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "stead", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{claudeTool}}
		case "tools/call":
			content, ok := s.results[req.Message.Params.Meta.ToolUseID]
			if !ok || req.Message.Params.Name != "python_repl" {
				return errors.New("provider failed (claude_cli_tool_execution): claude CLI called a tool without an Stead result")
			}
			delete(s.results, req.Message.Params.Meta.ToolUseID)
			result = map[string]any{"content": mcpContent(content)}
		}
		id := req.Message.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		return s.reply(ev.RequestID, map[string]any{"mcp_response": map[string]any{"jsonrpc": "2.0", "id": id, "result": result}})
	case "hook_callback":
		return s.hook(ev)
	case "can_use_tool":
		held := claudeHeld{RequestID: ev.RequestID, Input: req.Input}
		if call := nativeCallByID(s.open, req.ToolUseID); call != nil && call.allowed && call.tool == req.ToolName && s.native.refuses(req.ToolName, req.Input) == "" {
			return s.allow(held)
		}
		if _, ok := s.results[req.ToolUseID]; ok && req.ToolName == claudeToolName {
			return s.allow(held)
		}
		if req.ToolName != claudeToolName || !slices.ContainsFunc(s.calls, func(c ToolCall) bool { return c.ID == req.ToolUseID }) {
			return errors.New("provider failed (unsupported_tool_call): claude CLI requested a tool other than python_repl")
		}
		s.held[req.ToolUseID] = held
		return nil
	}
	return s.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": ev.RequestID, "error": "unsupported control request"}})
}

// claudeStop carries model stop information from assistant, delta and result frames.
type claudeStop struct {
	StopReason  string `json:"stop_reason"`
	StopDetails struct {
		Category string `json:"category"`
	} `json:"stop_details"`
}

// refusalCategories are the ones the Anthropic API documents. Its explanation
// is upstream text and stays out of the failure.
var refusalCategories = []string{"cyber", "cryptanalysis", "bio", "frontier_llm", "reasoning_extraction", "general_harms"}

func providerRefusal(category string) error {
	if !slices.Contains(refusalCategories, category) {
		category = "refusal"
	}
	return &bridgeFailure{code: "provider_refusal", message: "Provider declined the request (" + category + ")"}
}

func (stop claudeStop) refusal() error {
	switch stop.StopReason {
	case "refusal":
		return providerRefusal(stop.StopDetails.Category)
	case "sensitive":
		return providerRefusal("")
	}
	return nil
}

// assistant merges per-block assistant events of the single model response.
func (s *claudeSession) assistant(ev claudeEvent) error {
	var message struct {
		ID      string            `json:"id"`
		Model   string            `json:"model"`
		Content []json.RawMessage `json:"content"`
		claudeStop
	}
	if json.Unmarshal(ev.Message, &message) != nil {
		return errors.New("provider failed (claude_cli_protocol): malformed assistant event")
	}
	// The CLI reports a refusal as an assistant event with error invalid_request.
	if err := message.refusal(); err != nil {
		return err
	}
	if ev.Error != "" {
		s.failure = ev.failure(ev.Error, s.output)
		return nil
	}
	if s.steer != "" {
		return errSteerMissed
	}
	if s.messageID != "" && message.ID != s.messageID {
		return errors.New("provider failed (claude_cli_protocol): claude CLI produced more than one model response")
	}
	s.messageID, s.nativeModel, s.output = message.ID, message.Model, true
	for _, raw := range message.Content {
		var block struct {
			Type      string          `json:"type"`
			Text      *string         `json:"text"`
			Thinking  *string         `json:"thinking"`
			Signature string          `json:"signature"`
			Data      string          `json:"data"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
		}
		if json.Unmarshal(raw, &block) != nil {
			return errors.New("provider failed (claude_cli_protocol): malformed content block")
		}
		// Keep only replayable fields; CLI annotations such as "caller" stay out.
		var kept any
		switch {
		case block.Type == "text" && block.Text != nil:
			kept = map[string]any{"type": "text", "text": *block.Text}
		case block.Type == "thinking" && block.Thinking != nil:
			kept = map[string]any{"type": "thinking", "thinking": *block.Thinking, "signature": block.Signature}
		case block.Type == "redacted_thinking" && block.Data != "":
			kept = map[string]any{"type": "redacted_thinking", "data": block.Data}
		case block.Type == "tool_use":
			if s.native != nil && s.known(block.ID) {
				return errors.New("provider failed (claude_cli_protocol): claude CLI used a tool call ID twice")
			}
			if s.native.allows(block.Name) && block.ID != "" {
				// ProviderData never has it: a replay must not look like a call to run.
				s.natives = append(s.natives, &nativeCall{id: block.ID, tool: block.Name, input: block.Input})
				continue
			}
			if block.Name != claudeToolName || block.ID == "" {
				return errors.New("provider failed (unsupported_tool_call): claude CLI returned a tool other than python_repl")
			}
			dec := json.NewDecoder(bytes.NewReader(block.Input))
			dec.DisallowUnknownFields()
			var args struct {
				Code *string `json:"code"`
			}
			if dec.Decode(&args) != nil || args.Code == nil {
				return errors.New("provider failed (invalid_tool_call): claude CLI returned invalid python_repl arguments")
			}
			arguments, _ := json.Marshal(map[string]string{"code": *args.Code})
			s.calls = append(s.calls, ToolCall{ID: block.ID, Name: "python_repl", Arguments: arguments})
			kept = map[string]any{"type": "tool_use", "id": block.ID, "name": claudeToolName, "input": map[string]string{"code": *args.Code}}
		default:
			return errors.New("provider failed (claude_cli_protocol): unsupported content block")
		}
		encoded, _ := json.Marshal(kept)
		s.blocks = append(s.blocks, encoded)
	}
	return nil
}

// await reads events until a result, or until a model response that stops for
// tool use is complete, answering control requests on the way.
func (s *claudeSession) await() (claudeEvent, error) {
	ended := false // the response, with tool calls
	run := s.ctx
	defer func() { s.ctx = run }()
	for {
		ev, err := s.next()
		if err != nil {
			if run.Err() == nil && s.ctx.Err() != nil {
				err = fmt.Errorf("%w: the claude CLI (version %s) did not ask Stead about its tool calls within %v", errNativeUnavailable, s.version, questionTimeout)
			}
			return ev, err
		}
		if ev.ParentToolUseID != "" && (ev.Type == "assistant" || ev.Type == "stream_event") {
			continue
		}
		switch ev.Type {
		case "control_request":
			err = s.control(ev)
		case "assistant":
			err = s.assistant(ev)
		case "user":
			err = s.nativeResults(ev)
		case "stream_event":
			var stream struct {
				Type  string       `json:"type"`
				Delta claudeStop   `json:"delta"`
				Usage *claudeUsage `json:"usage"`
			}
			if json.Unmarshal(ev.Event, &stream) != nil {
				return ev, errors.New("provider failed (claude_cli_protocol): malformed stream event")
			}
			switch stream.Type {
			case "message_start":
				s.output = true
				err = s.requesting()
			case "message_delta":
				if err := stream.Delta.refusal(); err != nil {
					return ev, err
				}
				s.stopReason, s.usage = stream.Delta.StopReason, stream.Usage
			case "message_stop":
				ended = s.stopReason == "tool_use" || len(s.calls)+len(s.natives) > 0
				if ended && s.stopReason != "tool_use" {
					return ev, nil // finish refuses it; nobody would answer the calls
				}
				if ended && !s.holds() {
					var cancel context.CancelFunc
					s.ctx, cancel = context.WithTimeout(run, questionTimeout)
					defer cancel()
				}
			}
		case "command_lifecycle":
			if ev.CommandUUID == s.steer && ev.State == "started" {
				s.steer = ""
			}
		case "system":
			if ev.Subtype == "init" {
				s.version = ev.Version
				s.offered = ev.Tools
				err = s.native.hasTools(s.offered)
			} else if ev.Subtype == "status" && ev.Status == "requesting" {
				err = s.requesting()
			}
		case "result":
			return ev, ev.refusal()
		}
		// One response is one step, also when it has only native calls: the step
		// ends when the CLI cannot go on without an answer.
		if err != nil || ended && s.holds() {
			return ev, err
		}
	}
}

// acknowledged reports that ack took a message without a model request.
func (s *claudeSession) acknowledged(ack claudeEvent) bool {
	return ack.Type == "result" && ack.NumTurns == 0 && !ack.IsError && s.messageID == ""
}

// replay sends canonical history to a fresh process. Every user message but
// the last is acknowledged without a model turn; the last one queries.
func (s *claudeSession) replay(history []claudeMessage) error {
	noQuery := false
	for i, m := range history {
		frame := claudeFrame{Type: m.Role, Message: m}
		if m.Role == "user" && i < len(history)-1 {
			frame.ShouldQuery = &noQuery
		}
		if err := s.send(frame); err != nil {
			return err
		}
		if frame.ShouldQuery == nil {
			continue
		}
		ack, err := s.await()
		if err != nil {
			return err
		}
		if !s.acknowledged(ack) {
			return errors.New("provider failed (claude_cli_replay): claude CLI did not acknowledge history replay")
		}
	}
	return nil
}

// finish reads the step's model response and builds the Stead result.
func (s *claudeSession) finish(model string) (Result, error) {
	final, err := s.await()
	if err != nil {
		return Result{}, err
	}
	if s.failure != nil {
		return Result{}, s.failure
	}
	if s.messageID == "" {
		return Result{}, fmt.Errorf("provider failed (claude_cli_failed): claude CLI ended without a model response (%s)", among(claudeEnds, final.Subtype))
	}
	if len(s.results) > 0 || slices.ContainsFunc(s.open, func(call *nativeCall) bool { return call.allowed && call.state == "" }) {
		return Result{}, errors.New("provider failed (claude_cli_protocol): claude CLI continued without the results of its tool calls")
	}
	stop := "stop"
	if len(s.calls) > 0 || len(s.natives) > 0 {
		stop = "toolUse"
		if s.toolsDisabled {
			return Result{}, errors.New("provider returned tools when disabled")
		}
		if s.stopReason != "tool_use" {
			return Result{}, fmt.Errorf("provider failed (claude_cli_failed): unexpected tool boundary (%s)", among(claudeStops, s.stopReason))
		}
		if final.Type == "result" {
			return Result{}, errors.New("provider failed (claude_cli_protocol): claude CLI ended its turn without the results of its tool calls")
		}
	} else if s.stopReason == "max_tokens" {
		return Result{}, errors.New("provider failed (output_limit): claude CLI stopped at the output token limit")
	} else if final.Type != "result" || final.Subtype != "success" || final.IsError {
		return Result{}, fmt.Errorf("provider failed (claude_cli_failed): %s", among(claudeEnds, final.Subtype))
	}
	s.window = final.ModelUsage[s.nativeModel].ContextWindow
	data, err := json.Marshal(map[string]any{"version": 1, "provider": ClaudeCLIProvider, "model": model, "message": claudeNative{
		Role: "assistant", Provider: ClaudeCLIProvider, Model: model, API: claudeAPI, Content: s.blocks, StopReason: stop,
		NativeModel: s.nativeModel, ClaudeCodeVersion: s.version,
	}})
	if err != nil {
		return Result{}, err
	}
	result := Result{Text: blocksText(s.blocks), ToolCalls: s.calls, ProviderData: data, ServedModel: s.nativeModel}
	if result.ToolCalls == nil {
		result.ToolCalls = []ToolCall{}
	}
	if result.NativeRows = s.nativeRows(); len(result.NativeRows) > 0 && len(s.calls) == 0 {
		result.ProviderData = nil // its text and rows are the whole record
	}
	result.Usage = s.usage.result()
	return result, nil
}

func blocksText(blocks []json.RawMessage) string {
	var text strings.Builder
	for _, raw := range blocks {
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &block)
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return text.String()
}

func (u *claudeUsage) result() *Usage {
	if u == nil || u.Input == nil || u.Output == nil || u.CacheRead == nil || u.CacheWrite == nil {
		return nil
	}
	return &Usage{Input: *u.Input, Output: *u.Output, CacheRead: *u.CacheRead, CacheWrite: *u.CacheWrite,
		TotalTokens: *u.Input + *u.Output + *u.CacheRead + *u.CacheWrite}
}

// claudeConfig is what a process was started with; any change needs a new process.
type claudeConfig struct {
	system, model, thinking string
	maxOutputTokens         int
	toolsDisabled           bool
	native                  string // NativeTools.Names, one per line
	discover                string // see ClaudeCLI.discover
}

func claudeConfigOf(req Request) claudeConfig {
	c := claudeConfig{system: req.System, model: req.Model, thinking: req.Thinking, toolsDisabled: req.ToolsDisabled}
	if req.MaxOutputTokens != nil {
		c.maxOutputTokens = *req.MaxOutputTokens
	}
	if req.Native != nil {
		c.native = strings.Join(req.Native.Names, "\n")
	}
	return c
}

// claudeProc is one running claude process. Parked between steps, it is only
// a prompt cache: Go history stays authoritative and the divergence guard
// discards the process whenever history no longer extends what it has seen.
// session is its native session id, or empty for a process that persists no
// session; resumed says it continues a session an earlier process wrote.
type claudeProc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan []byte
	done     chan struct{}
	exited   chan struct{}
	dir      string
	stop     func()      // kills the process group at once
	finish   func() bool // lets an idle process exit; see start
	reap     func()
	config   claudeConfig
	version  string
	window   int
	session  string
	resumed  bool
	diverged bool
	readErr  error
	started  time.Time
	used     time.Time
	// seen holds the encoded messages in the process context, as they were
	// sent. pending lists the tool_use ids of its last response; held
	// their unanswered permissions.
	seen    [][]byte
	pending []string
	held    map[string]claudeHeld
	// connectors are added before the first step.
	connectors map[string]any
	// natives are the native calls of the last response; hooks and batch are
	// the open questions about them. What the process writes while it waits
	// stays in lines for the next step. run is done when their run has ended;
	// release stops watching it.
	natives []*nativeCall
	hooks   []claudeEvent
	batch   *claudeEvent
	run     context.Context
	release func() bool
	// rows were recorded during the last step.
	rows []Message
	// unlisted is set by stop when commands of native tools may have outlived
	// the process; it is read after reap.
	unlisted bool
}

// launch starts a process of a conversation with the connectors it names.
func (c *ClaudeCLI) launch(ctx context.Context, cfg claudeConfig, dir, session string, resume bool) (*claudeProc, error) {
	_, names := splitNativeTools(strings.Split(cfg.native, "\n"))
	connectors, err := c.connectorConfigs(ctx, names)
	if err != nil {
		return nil, err
	}
	p, err := c.start(cfg, dir, session, resume)
	if err == nil {
		p.connectors = connectors
	}
	return p, err
}

// start runs claude in a throw-away directory without a native session when
// dir is empty. Otherwise dir is the conversation's working directory and the
// process starts session, or resumes it. The system prompt is read on every
// request, so a resumed session follows the current one.
func (c *ClaudeCLI) start(cfg claudeConfig, dir, session string, resume bool) (*claudeProc, error) {
	temp := dir == ""
	var err error
	if temp {
		dir, err = os.MkdirTemp("", "stead-claude-")
	} else {
		err = conversationDir(dir)
	}
	if err != nil {
		return nil, err
	}
	removeAll := func() {
		if temp {
			os.RemoveAll(dir)
		}
	}
	systemFile := filepath.Join(dir, "system.md")
	if err = os.WriteFile(systemFile, []byte(cfg.system), 0600); err != nil {
		removeAll()
		return nil, err
	}
	tools, nativeFlags, nativeEnv := "", []string(nil), []string(nil)
	if cfg.native != "" {
		tools, nativeFlags, nativeEnv = nativeArgs(strings.Split(cfg.native, "\n"))
	}
	if cfg.discover == discoverBuiltins {
		tools, nativeEnv = "default", []string{"CLAUDE_CODE_ARTIFACT=1"}
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", cfg.model, "--system-prompt-file", systemFile, "--system-prompt-snapshot", "off", "--tools", tools, "--safe-mode",
		"--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands",
		"--permission-prompt-tool", "stdio", "--mcp-config", `{"mcpServers":{"stead":{"type":"sdk","name":"stead"}}}`}
	// Other claude sessions of the owner can write to this one by default: their
	// text would reach the model, past Stead's history and budgets.
	args = append(args, "--settings", `{"crossSessionInbound":"refuse"}`)
	if cfg.discover == discoverConnectors {
		args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--safe-mode" || arg == "--strict-mcp-config" })
	}
	args = append(args, nativeFlags...)
	switch {
	case temp:
		args = append(args, "--no-session-persistence")
	case resume:
		args = append(args, "--resume", session)
	default:
		args = append(args, "--session-id", session)
	}
	if cfg.thinking != "" {
		args = append(args, "--effort", cfg.thinking)
	}
	cmd := exec.Command(c.Command, args...)
	cmd.Dir = dir
	// Stead owns compaction, budgets, memory and instructions; native retries would add hidden requests.
	// Stead bounds tool output itself, so the CLI must not truncate results served through tools/call.
	cmd.Env = append(c.environment(), "ENABLE_TOOL_SEARCH=false", "CLAUDE_CODE_MAX_RETRIES=0", "DISABLE_AUTO_COMPACT=1",
		"CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "DISABLE_AUTOUPDATER=1",
		"MAX_MCP_OUTPUT_TOKENS=200000")
	cmd.Env = append(cmd.Env, nativeEnv...)
	if cfg.maxOutputTokens > 0 {
		cmd.Env = append(cmd.Env, "CLAUDE_CODE_MAX_OUTPUT_TOKENS="+strconv.Itoa(cfg.maxOutputTokens))
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		removeAll()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		removeAll()
		return nil, err
	}
	// Stderr nil goes to /dev/null without a copy goroutine that Wait would join.
	if err = cmd.Start(); err != nil {
		removeAll()
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("provider failed (claude_cli_missing): claude CLI is not installed or not on PATH")
		}
		return nil, fmt.Errorf("start claude CLI: %w", err)
	}
	now := time.Now()
	p := &claudeProc{cmd: cmd, stdin: stdin, lines: make(chan []byte, 64), done: make(chan struct{}), exited: make(chan struct{}),
		dir: dir, config: cfg, session: session, resumed: resume, started: now, used: now, held: map[string]claudeHeld{}}
	group := -cmd.Process.Pid
	var stopOnce, reapOnce sync.Once
	// stop must run before Wait, which frees the process ID for others.
	// SIGKILL comes first: on SIGTERM or a closed stdin the CLI settles an open
	// tool call as refused and asks the model again before it exits. Closing
	// stdin then returns a blocked write.
	p.stop = func() {
		stopOnce.Do(func() {
			if cfg.native != "" {
				p.unlisted = !killTree(cmd.Process.Pid)
			}
			_ = syscall.Kill(group, syscall.SIGKILL)
			_ = stdin.Close()
		})
	}
	// finish is only for a process that waits for the next user message and whose
	// session is resumed later: it lets the CLI complete the transcript. It is
	// false when the output held anything unexpected, or when the CLI had not
	// exited after 5 s and was killed: its transcript may be cut off.
	p.finish = func() bool {
		_ = syscall.Kill(group, syscall.SIGTERM)
		_ = stdin.Close()
		timer := time.AfterFunc(5*time.Second, p.stop)
		clean := p.settle()
		awaitExit(cmd.Process.Pid)
		timer.Stop()
		p.stop() // what is left of the group; the CLI itself has exited
		_ = cmd.Wait()
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		return clean && ok && !(status.Signaled() && status.Signal() == syscall.SIGKILL)
	}
	groupAlive := func() bool { return syscall.Kill(group, 0) == nil }
	// reap returns only when the whole process group is gone.
	p.reap = func() {
		reapOnce.Do(func() {
			p.stop()
			close(p.done)
			// Wait closes stdout after exit, which also ends the reader.
			_ = cmd.Wait()
			<-p.exited
			for i := 0; groupAlive() && i < 50; i++ {
				time.Sleep(20 * time.Millisecond)
			}
			removeAll()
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
				p.readErr = errors.New("output discarded")
				return
			}
		}
		p.readErr = scanner.Err()
	}()
	initialize := map[string]any{"subtype": "initialize"}
	if cfg.native != "" {
		initialize["hooks"] = nativeHooks()
	}
	init := map[string]any{"type": "control_request", "request_id": "stead-init", "request": initialize}
	data, _ := json.Marshal(init)
	// A CLI that already exited (one that cannot resume its session) fails the step instead.
	_, _ = stdin.Write(append(data, '\n'))
	return p, nil
}

// awaitExit returns when the child has exited, and leaves it to be waited for:
// until then its process ID, also as that of its group, stays its own.
func awaitExit(pid int) {
	const byPID = 1     // P_PID on macOS and Linux
	var info [16]uint64 // siginfo_t has at most 128 bytes
	for errno := syscall.EINTR; errno == syscall.EINTR; {
		_, _, errno = syscall.Syscall6(syscall.SYS_WAITID, byPID, uintptr(pid), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOWAIT, 0, 0)
	}
}

// drain reads what the parked process wrote between steps. Only rate-limit and
// system notices and the permission requests of pending calls are expected;
// anything else, or an exited process, means it diverged from Stead's history,
// and so did its native session. A process with native tools that waits for an
// answer is only checked to be alive: its output is for the next step.
func (p *claudeProc) drain() bool {
	if p.config.native != "" && p.waits() {
		// The next step reads the output: it may hold further questions.
		select {
		case <-p.exited:
			return false
		default:
			return true
		}
	}
	for !p.diverged {
		select {
		case line, ok := <-p.lines:
			p.diverged = !ok || !p.expected(line)
		default:
			return true
		}
	}
	return false
}

// settle reads the output of the stopped process through the end of the
// stream. It is true when the stream ended within the kill deadline, was read
// whole, and held only expected events.
func (p *claudeProc) settle() bool {
	timeout := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				return p.readErr == nil && !p.diverged
			}
			if !p.expected(line) {
				p.diverged = true
			}
		case <-timeout:
			return false
		}
	}
}

func (p *claudeProc) expected(line []byte) bool {
	var ev claudeEvent
	if json.Unmarshal(line, &ev) != nil {
		return false
	}
	switch ev.Type {
	case "rate_limit_event":
		return true
	case "system":
		// With native tools, a request that no step has asked for.
		return p.config.native == "" || ev.Status != "requesting"
	case "control_request":
		var req struct {
			Subtype   string          `json:"subtype"`
			ToolName  string          `json:"tool_name"`
			ToolUseID string          `json:"tool_use_id"`
			Input     json.RawMessage `json:"input"`
		}
		if json.Unmarshal(ev.Request, &req) != nil || req.Subtype != "can_use_tool" || req.ToolName != claudeToolName || !slices.Contains(p.pending, req.ToolUseID) {
			return false
		}
		p.held[req.ToolUseID] = claudeHeld{RequestID: ev.RequestID, Input: req.Input}
		return true
	}
	return false
}

// steerable reports that everything after the last tool result can go to the
// CLI beside it. The CLI presents such text as a new message of the user, so it
// must be the owner's, and holds back text that begins like a command.
func steerable(messages []Message) bool {
	for _, m := range slices.Backward(messages) {
		if m.Role != "user" {
			break
		}
		if !m.Owner || strings.HasPrefix(strings.TrimSpace(m.Text), "/") {
			return false
		}
	}
	return true
}

// resume returns the new tail if history is exactly what the process has seen
// plus results for its pending calls, or plus one user message after a turn.
// owners says that what follows the results is steerable.
func (p *claudeProc) resume(history []claudeMessage, cfg claudeConfig, owners bool) (claudeMessage, bool) {
	// The CLI turn of pending calls keeps its system prompt; a change (a memory
	// write by the call, say) applies from the next turn on. Native calls have
	// not run yet: with another prompt the model decides again.
	if len(p.pending) > 0 {
		cfg.system = p.config.system
	}
	if !p.drain() || cfg != p.config || p.run != nil && p.run.Err() != nil {
		return claudeMessage{}, false
	}
	if len(p.pending) == 0 && len(p.natives) > 0 {
		note, ok := p.asked(history)
		return claudeMessage{Role: "user", Content: []any{map[string]string{"type": "text", "text": note}}}, ok
	}
	if len(history) != len(p.seen)+1 {
		return claudeMessage{}, false
	}
	for i, m := range history[:len(p.seen)] {
		if encoded, _ := json.Marshal(m); !bytes.Equal(encoded, p.seen[i]) {
			return claudeMessage{}, false
		}
	}
	tail := history[len(history)-1]
	results := 0
	for _, block := range tail.Content {
		b, ok := block.(map[string]any)
		if !ok || b["type"] != "tool_result" {
			continue
		}
		if results >= len(p.pending) || b["tool_use_id"] != p.pending[results] {
			return claudeMessage{}, false
		}
		results++
	}
	if len(p.pending) > 0 && (results != len(p.pending) || len(tail.Content) != results && !owners) {
		return claudeMessage{}, false
	}
	return tail, true
}

// step sends the new input and reads one model response. Cancellation stops
// the process; the caller reaps it.
func (p *claudeProc) step(ctx context.Context, req Request, history []claudeMessage, tail *claudeMessage) (Result, error) {
	stopped := context.AfterFunc(ctx, p.stop)
	s := &claudeSession{ctx: ctx, stdin: p.stdin, lines: p.lines, toolsDisabled: req.ToolsDisabled, version: p.version, held: map[string]claudeHeld{}, native: req.Native, open: p.natives, unasked: p.waits()}
	hooks, batch := p.hooks, p.batch
	p.hooks, p.batch = nil, nil
	err := s.connect(p.connectors)
	p.connectors = nil
	switch {
	case err != nil:
	case tail == nil:
		err = s.replay(history)
	case p.waits():
		s.results = map[string]any{}
		if len(p.pending) == 0 {
			s.note = tail.Content[0].(map[string]string)["text"]
			tail = &claudeMessage{}
		}
		for _, block := range tail.Content[:len(p.pending)] {
			b := block.(map[string]any)
			s.results[b["tool_use_id"].(string)] = b["content"]
		}
		if message := tail.Content[len(p.pending):]; len(message) > 0 {
			// Before the results: the CLI adds it to the request that has them.
			s.steer = newSessionID()
			err = s.send(claudeFrame{Type: "user", UUID: s.steer, Message: claudeMessage{Role: "user", Content: message}})
		}
		for _, id := range p.pending {
			if held, ok := p.held[id]; ok && err == nil {
				err = s.allow(held)
			}
		}
		if batch != nil {
			hooks = append(hooks, *batch)
		}
		for _, ev := range hooks {
			if err == nil {
				err = s.hook(ev)
			}
		}
	default:
		err = s.send(claudeFrame{Type: "user", Message: *tail})
	}
	var result Result
	if err == nil {
		err = retryTransient(ctx, func() (err error) {
			if s.failure != nil {
				// A user message without content makes the CLI send the failed
				// request again, unchanged and from the same cache.
				s.failure = nil
				if err = s.send(claudeFrame{Type: "user", Message: claudeMessage{Role: "user", Content: []any{}}}); err != nil {
					return err
				}
			}
			result, err = s.finish(req.Model)
			return err
		})
	}
	if !stopped() && err == nil {
		err = ctx.Err()
	}
	p.version, p.rows = s.version, s.rows
	if err != nil {
		return Result{}, err
	}
	p.window, p.held, p.pending, p.natives, p.hooks, p.batch = s.window, s.held, nil, s.natives, s.hooks, s.batch
	for _, call := range s.calls {
		p.pending = append(p.pending, call.ID)
	}
	return result, nil
}

func (c *ClaudeCLI) Complete(ctx context.Context, req Request) (Result, error) {
	if req.Purpose != "" && (req.Purpose != "summary" || !req.ToolsDisabled) {
		return Result{}, errors.New("purpose must be summary with tools disabled, or omitted")
	}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens <= 0 {
		return Result{}, errors.New("maxOutputTokens must be a positive safe integer")
	}
	if err := c.ValidateModel(ctx, req.Provider, req.Model, req.Thinking); err != nil {
		return Result{}, err
	}
	if req.Native != nil {
		// A list that an earlier release stored can name a tool refused since.
		if err := ValidateNativeTools(req.Native.Names); err != nil {
			return Result{}, fmt.Errorf("%w: %v", errNativeUnavailable, err)
		}
	}
	history, err := claudeHistory(req)
	if err != nil {
		return Result{}, err
	}
	cfg := claudeConfigOf(req)
	var p *claudeProc
	var tail *claudeMessage
	if req.Conversation != "" {
		unlock, err := c.conversations.lock(ctx, req.Conversation)
		if err != nil {
			return Result{}, err
		}
		defer unlock()
		if p = c.take(req.Conversation); p != nil {
			if t, ok := p.resume(history, cfg, steerable(req.Messages)); ok {
				tail = &t
			} else {
				c.retire(req.Conversation, p)
				p = nil
			}
		} else if err = c.conversations.evicted(ctx, req.Conversation); err != nil {
			return Result{}, err
		}
	}
	if err = ctx.Err(); err != nil {
		if p != nil {
			p.reap()
		}
		return Result{}, err
	}
	dir, canonical := "", ""
	var record store.CLISession
	if req.Conversation != "" && c.Sessions != nil {
		dir = filepath.Join(c.Home, req.Conversation)
		if err = conversationDir(dir); err == nil {
			canonical, err = c.canonical(req.Conversation)
		}
		if err == nil {
			record, _, err = c.Sessions.CLISession(ctx, req.Conversation, ClaudeCLIProvider)
		}
		if err != nil {
			if p != nil {
				p.reap()
			}
			return Result{}, err
		}
		if record.Dir != canonical {
			// A record copied from another Stead home, or made with another
			// ConfigDir, names a session that is neither resumed nor deleted here.
			record = store.CLISession{}
		}
	}
	if p == nil {
		if t, ok := c.resumable(record, history); ok {
			tail = &t
			p, err = c.launch(ctx, cfg, dir, record.SessionID, true)
		} else if err = c.removeSession(record.SessionID); err == nil {
			// The new session replaces the conversation's earlier one.
			p, err = c.launch(ctx, cfg, dir, newSessionID(), false)
		}
		if err != nil {
			return Result{}, err
		}
	}
	if dir != "" {
		// A step that fails or is interrupted leaves the session unknown: until
		// it succeeds, the record names the session but cannot resume it.
		if err = c.own(ctx, req.Conversation, canonical, p.session); err != nil {
			p.reap()
			return Result{}, err
		}
	}
	result, err := p.step(ctx, req, history, tail)
	unresumed := p.resumed && p.version == "" && !errors.Is(err, errNativeUnavailable)
	if err != nil && ctx.Err() == nil && (unresumed || errors.Is(err, errSteerMissed)) {
		// The CLI could not resume its session (an update, a transcript
		// cleanup): it exits before it initializes. Or it left the owner's
		// message out of the request. A new session replays.
		p.reap()
		if err = c.removeSession(p.session); err == nil {
			p, err = c.launch(ctx, cfg, dir, newSessionID(), false)
		}
		if err != nil {
			return Result{}, err
		}
		if dir != "" {
			if err = c.own(ctx, req.Conversation, canonical, p.session); err != nil {
				p.reap()
				return Result{}, err
			}
		}
		result, err = p.step(ctx, req, history, nil)
	}
	if err != nil || req.Conversation == "" {
		p.reap()
		return result, errors.Join(err, p.recordLeft(req.Native))
	}
	if len(p.rows)+len(result.NativeRows) > 0 {
		// The next request has them too, in the order the engine keeps them:
		// refused calls before a python_repl response, requested ones after the text.
		req.Messages = append(slices.Clone(req.Messages), p.rows...)
		if len(result.ProviderData) == 0 && result.Text != "" {
			req.Messages = append(req.Messages, Message{Role: "assistant", Text: result.Text})
		}
		req.Messages = append(req.Messages, result.NativeRows...)
		if history, err = claudeHistory(req); err != nil {
			p.reap()
			return result, nil
		}
	}
	p.seen = nil
	for _, m := range history {
		encoded, _ := json.Marshal(m)
		p.seen = append(p.seen, encoded)
	}
	var native struct {
		Message claudeNative `json:"message"`
	}
	_ = json.Unmarshal(result.ProviderData, &native)
	blocks := make([]any, len(native.Message.Content))
	for i, block := range native.Message.Content {
		blocks[i] = block
	}
	if len(blocks) > 0 {
		encoded, _ := json.Marshal(claudeMessage{Role: "assistant", Content: blocks})
		p.seen = append(p.seen, encoded)
	}
	p.used = time.Now()
	c.learnWindow(ctx, req.Model, p.window)
	if dir != "" {
		// A cache: a failed write costs a replay. The fingerprint follows when
		// the process has ended (retire).
		_ = c.Sessions.PutCLISession(ctx, store.CLISession{Conversation: req.Conversation, Provider: ClaudeCLIProvider, SessionID: p.session, Dir: canonical,
			SeenCount: len(p.seen), SeenHash: seenHash(p.seen...)})
	}
	p.run, p.release = nil, nil
	c.park(req.Conversation, p)
	if p.waits() {
		c.endWithRun(ctx, req.Conversation, p)
	}
	return result, nil
}

// resumable returns the new user message when history is what the recorded
// session has seen plus that message, and the session's transcript is still
// the file its last process left: not a copy, not a restored backup's older
// state, not written since. A tool result is not resumed: the call it answers
// was lost with its process.
func (c *ClaudeCLI) resumable(record store.CLISession, history []claudeMessage) (claudeMessage, bool) {
	n := record.SeenCount
	if path, err := c.transcript(record.SessionID); err != nil || record.Fingerprint == "" || fileFingerprint(path) != record.Fingerprint || len(history) != n+1 {
		return claudeMessage{}, false
	}
	seen := make([][]byte, n)
	for i, m := range history[:n] {
		seen[i], _ = json.Marshal(m)
	}
	tail := history[n]
	if seenHash(seen...) != record.SeenHash || slices.ContainsFunc(tail.Content, func(block any) bool {
		b, ok := block.(map[string]any)
		return ok && b["type"] == "tool_result"
	}) {
		return claudeMessage{}, false
	}
	return tail, true
}

// newSessionID returns a random UUID; the CLI refuses to reuse one.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (c *ClaudeCLI) take(conversation string) *claudeProc {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.parked[conversation]
	delete(c.parked, conversation)
	if p != nil && p.release != nil {
		p.release()
	}
	return p
}

// endWithRun ends the parked process, which waits for the answer about its
// calls, as soon as the run is over: only a later step of it may answer.
func (c *ClaudeCLI) endWithRun(run context.Context, conversation string, p *claudeProc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.parked[conversation] != p {
		return
	}
	p.run = run
	p.release = context.AfterFunc(run, func() {
		c.mu.Lock()
		if c.parked[conversation] != p {
			c.mu.Unlock()
			return
		}
		end := c.evictLocked(conversation)
		c.ending.Add(1)
		c.mu.Unlock()
		defer c.ending.Done()
		end()
	})
}

// park keeps p for the conversation, evicting the least recently used process
// beyond MaxParked (default 4).
func (c *ClaudeCLI) park(conversation string, p *claudeProc) {
	limit := c.MaxParked
	if limit == 0 {
		limit = 4
	}
	var evicted []func()
	c.mu.Lock()
	if c.closed {
		evicted = append(evicted, p.reap)
	} else {
		if c.parked == nil {
			c.parked = map[string]*claudeProc{}
		}
		c.parked[conversation] = p
		for len(c.parked) > limit {
			oldest := ""
			for key, q := range c.parked {
				if oldest == "" || q.used.Before(c.parked[oldest].used) {
					oldest = key
				}
			}
			evicted = append(evicted, c.evictLocked(oldest))
		}
	}
	c.mu.Unlock()
	reapAll(evicted)
}

// evictLocked removes the conversation's parked process and returns its
// retirement, which ends the conversation's exiting mark; c.mu is held.
func (c *ClaudeCLI) evictLocked(conversation string) func() {
	p := c.parked[conversation]
	delete(c.parked, conversation)
	if p.release != nil {
		p.release()
	}
	done := c.conversations.evicting(conversation)
	return func() { c.retire(conversation, p); done() }
}

// retire ends a parked process of the conversation. One that waits for the
// next user message may exit by itself: when its output ended in time and held
// only expected events, the fingerprint of the session's transcript completes
// the record, so a later process may resume the session. Any other process is
// killed, its record stays unresumable, and a replay follows.
func (c *ClaudeCLI) retire(conversation string, p *claudeProc) {
	// With an open question the session is not what the history says.
	idle := p.drain() && len(p.pending) == 0 && len(p.natives) == 0
	resumable := idle && c.Sessions != nil && p.session != "" && p.finish()
	p.reap()
	if !resumable {
		return
	}
	ctx := context.Background()
	record, found, err := c.Sessions.CLISession(ctx, conversation, ClaudeCLIProvider)
	if err != nil || !found || record.SessionID != p.session || record.SeenHash == "" {
		return
	}
	if path, err := c.transcript(p.session); err == nil {
		record.Fingerprint = fileFingerprint(path)
		_ = c.Sessions.PutCLISession(ctx, record)
	}
}

// own records session as the conversation's in the canonical dir, not
// resumable until a step of it succeeds.
func (c *ClaudeCLI) own(ctx context.Context, conversation, canonical, session string) error {
	return c.Sessions.PutCLISession(ctx, store.CLISession{Conversation: conversation, Provider: ClaudeCLIProvider, SessionID: session, Dir: canonical})
}

// canonical is the conversation's dir under the resolved Home, followed by a
// hash of ConfigDir when that is set: a session belongs to both. Records without
// ConfigDir stay as earlier releases wrote them, and those releases take any
// other record for another home's.
func (c *ClaudeCLI) canonical(conversation string) (string, error) {
	home, err := filepath.EvalSymlinks(c.Home)
	dir := filepath.Join(home, conversation)
	if c.ConfigDir != "" {
		dir += "#" + seenHash([]byte(c.ConfigDir))
	}
	return dir, err
}

func (c *ClaudeCLI) parkedFor(conversation string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.parked[conversation] != nil
}

// RemoveDeleted deletes the sessions and working directories of deleted
// conversations, unless a process of the conversation still runs.
func (c *ClaudeCLI) RemoveDeleted(ctx context.Context) error {
	if c.Sessions == nil {
		return nil
	}
	return c.conversations.removeDeleted(ctx, c.Sessions, ClaudeCLIProvider, c.Home, c.parkedFor, func(record store.CLISession) error {
		canonical, err := c.canonical(record.Conversation)
		if err != nil || record.Dir != canonical {
			// The session of another home or ConfigDir is not this one's to delete.
			return err
		}
		return c.removeSession(record.SessionID)
	})
}

// transcript finds a session's transcript by its id, a UUID unique to the
// session, in any of the CLI's project dirs. It is empty when no project dir
// has it; an unreadable dir, a non-regular file or more than one match is an
// error, so nothing acts on an uncertain lookup.
func (c *ClaudeCLI) transcript(session string) (string, error) {
	config := ""
	for _, v := range c.environment() {
		if key, value, _ := strings.Cut(v, "="); key == "CLAUDE_CONFIG_DIR" {
			config = value
		} else if key == "HOME" && config == "" {
			config = filepath.Join(value, ".claude")
		}
	}
	if session == "" {
		return "", nil
	}
	if config == "" {
		return "", errors.New("claude config dir is unknown")
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	found := ""
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(projects, entry.Name(), session+".jsonl")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err == nil && (!info.Mode().IsRegular() || found != "") {
			err = fmt.Errorf("claude transcript of session %s is ambiguous", session)
		}
		if err != nil {
			return "", err
		}
		found = path
	}
	return found, nil
}

// removeSession deletes the files the CLI keeps for a session Stead created:
// its transcript and the dir of the same name beside it. Nothing else in the
// project dir is touched, and nothing is deleted when the transcript is not
// found by its id. A failure does not name the config dir.
func (c *ClaudeCLI) removeSession(session string) error {
	path, err := c.transcript(session)
	if path != "" && err == nil {
		if err = removeRealDir(filepath.Join(filepath.Dir(path), session)); err == nil {
			err = os.Remove(path)
		}
	}
	var failed *os.PathError
	if errors.As(err, &failed) {
		return fmt.Errorf("remove claude session %s: %w", session, failed.Err)
	}
	return err
}

func reapAll(reaps []func()) {
	var wg sync.WaitGroup
	for _, reap := range reaps {
		wg.Add(1)
		go func() { defer wg.Done(); reap() }()
	}
	wg.Wait()
}

// EvictIdle reaps parked processes unused for IdleTimeout (default 10 minutes).
func (c *ClaudeCLI) EvictIdle() {
	timeout := c.IdleTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	var evicted []func()
	c.mu.Lock()
	for key, p := range c.parked {
		if time.Since(p.used) >= timeout {
			evicted = append(evicted, c.evictLocked(key))
		}
	}
	c.mu.Unlock()
	reapAll(evicted)
}

// Close reaps every parked process and stops parking; in-flight steps reap
// their process when they end.
func (c *ClaudeCLI) Close() {
	c.mu.Lock()
	c.closed = true
	var evicted []func()
	for key := range c.parked {
		evicted = append(evicted, c.evictLocked(key))
	}
	c.mu.Unlock()
	reapAll(evicted)
	c.ending.Wait()
}

// ClaudeCLIParked describes one parked process for status output.
type ClaudeCLIParked struct {
	Conversation string `json:"conversation"`
	AgeSeconds   int64  `json:"ageSeconds"`
	IdleSeconds  int64  `json:"idleSeconds"`
}

func (c *ClaudeCLI) Parked() []ClaudeCLIParked {
	c.mu.Lock()
	defer c.mu.Unlock()
	parked := []ClaudeCLIParked{}
	for key, p := range c.parked {
		parked = append(parked, ClaudeCLIParked{Conversation: key, AgeSeconds: int64(time.Since(p.started).Seconds()), IdleSeconds: int64(time.Since(p.used).Seconds())})
	}
	slices.SortFunc(parked, func(a, b ClaudeCLIParked) int { return strings.Compare(a.Conversation, b.Conversation) })
	return parked
}
