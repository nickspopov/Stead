package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// NativeTools are tools of the claude CLI that it runs itself beside
// python_repl. A response that calls one ends the step, like a python_repl
// call: Result.NativeRows has the calls, the CLI's permission question stays
// open, and only the next Complete of the same run allows them.
type NativeTools struct {
	// Names are the CLI's own: a built-in tool ("Artifact", "WebSearch") or a
	// connector of the owner's account ("claude.ai Gmail").
	Names []string
	// Record appends a row to the conversation's history while a call runs:
	// one before it is allowed and one with its outcome.
	Record func(Message) error
}

const connectorPrefix = "claude.ai "

var builtinTool = regexp.MustCompile(`^[A-Z][A-Za-z]*$`)

// ValidateNativeTools checks the form of the names; whether the CLI has them
// is known only when it runs.
func ValidateNativeTools(names []string) error {
	for _, name := range names {
		if slices.Contains(selfRunning, name) {
			return fmt.Errorf("%q works outside its call: it starts agents or wakes the model later, past Stead's budgets and history; use agents.spawn or jobs.schedule", name)
		}
		if len(name) > 200 || strings.ContainsFunc(name, unicode.IsControl) || !builtinTool.MatchString(name) && (!strings.HasPrefix(name, connectorPrefix) || strings.TrimSpace(name) != name) {
			return fmt.Errorf("%q is neither a claude CLI tool such as \"Artifact\" nor a connector such as \"claude.ai Gmail\"", name)
		}
	}
	return nil
}

// selfRunning tools are known to work outside their call: they start agents,
// here or in the cloud, or wake the model later. No step of Stead has checked
// the model requests that follow.
var selfRunning = []string{"Task", "Agent", "Workflow", "SendMessage", "SendToProject", "RemoteTrigger", "Monitor", "ScheduleWakeup", "CronCreate"}

func splitNativeTools(names []string) (builtins, connectors []string) {
	for _, name := range names {
		if strings.HasPrefix(name, connectorPrefix) {
			connectors = append(connectors, name)
		} else {
			builtins = append(builtins, name)
		}
	}
	return builtins, connectors
}

func (n *NativeTools) allows(tool string) bool {
	return n != nil && slices.ContainsFunc(n.Names, func(name string) bool {
		return tool == name || strings.HasPrefix(name, connectorPrefix) && strings.HasPrefix(tool, "mcp__"+claudeWireID.ReplaceAllString(name, "_")+"__")
	})
}

// refuses returns why a call must not run, or "". Naming a tool allows all of
// it, except the one action for which the CLI wants a person.
func (n *NativeTools) refuses(tool string, input json.RawMessage) string {
	var args struct {
		Action string `json:"action"`
	}
	if tool == "Artifact" && json.Unmarshal(input, &args) == nil && args.Action == "delete" {
		return "Stead: only the owner deletes an artifact, on claude.ai."
	}
	return ""
}

// nativeArgs are the command line arguments and variables beyond a run
// without native tools; tools is the value of --tools.
func nativeArgs(names []string) (tools string, args, env []string) {
	builtins, _ := splitNativeTools(names)
	// A background command that ends would make the CLI ask the model outside
	// every step.
	env = []string{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"}
	if slices.ContainsFunc(builtins, func(name string) bool { return strings.HasPrefix(name, "Artifact") }) {
		// The CLI adds the companions of Artifact by itself.
		var extra []string
		for _, name := range []string{"ArtifactComments", "ArtifactData"} {
			if !slices.Contains(builtins, name) {
				extra = append(extra, name)
			}
		}
		if len(extra) > 0 {
			args = []string{"--disallowedTools", strings.Join(extra, ",")}
		}
		env = append(env, "CLAUDE_CODE_ARTIFACT=1")
	}
	return strings.Join(builtins, ","), args, env
}

// killTree kills the processes that the CLI's tools started, which run in
// groups of their own and outlive it. The CLI is frozen first: it would report
// the end of a command to the model with one more request. A command that has
// detached itself from its parents is not found. Only children of cli and
// their children are touched, found by parent and never by name. It is false
// when one of them may be left; the caller then kills the CLI's group. The
// CLI must not have been waited for yet, so that its ID is still its own.
func killTree(cli int) bool {
	_ = syscall.Kill(-cli, syscall.SIGSTOP)
	ctx, cancel := context.WithTimeout(context.Background(), treeTimeout)
	defer cancel()
	type member struct {
		start  string
		frozen bool // it cannot end, so its ID stays its own ...
		seen   bool // ... if a later list still has it
	}
	known, complete := map[int]*member{}, true
	defer func() {
		for pid, m := range known {
			switch {
			case m.frozen && m.seen:
				_ = syscall.Kill(pid, syscall.SIGKILL)
			case m.frozen:
				_ = syscall.Kill(pid, syscall.SIGCONT)
			}
		}
	}()
	// A process can fork or end while the list is made: look until a list has
	// nothing new.
	for {
		table, err := listProcesses(ctx)
		if _, ok := table[cli]; err != nil || !ok {
			return false
		}
		tree := []int{cli}
		for pid, m := range known {
			now, listed := table[pid]
			if m.seen = listed && now.start == m.start; m.seen {
				tree = append(tree, pid)
				continue
			}
			// It ended before it was frozen. Another process can have its ID.
			if listed && m.frozen {
				_ = syscall.Kill(pid, syscall.SIGCONT)
			}
			delete(known, pid)
			complete = false
		}
		grown := false
		for i := 0; i < len(tree); i++ {
			for pid, process := range table {
				if process.parent != tree[i] || slices.Contains(tree, pid) {
					continue
				}
				frozen := syscall.Kill(pid, syscall.SIGSTOP) == nil
				known[pid] = &member{start: process.start, frozen: frozen}
				tree, grown, complete = append(tree, pid), true, complete && frozen
			}
		}
		if !grown {
			return complete
		}
	}
}

// treeTimeout bounds how long a Stop looks for the commands of native tools.
const treeTimeout = 5 * time.Second

type listedProcess struct {
	parent int
	start  string
}

func listProcesses(ctx context.Context) (map[int]listedProcess, error) {
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	table := map[int]listedProcess{}
	for line := range strings.Lines(string(out)) {
		var pid, parent int
		if fields := strings.Fields(line); len(fields) > 2 {
			if _, err := fmt.Sscan(line, &pid, &parent); err == nil {
				table[pid] = listedProcess{parent, strings.Join(fields[2:], " ")}
			}
		}
	}
	return table, err
}

// recordLeft adds a row for each call that was running when the process ended
// and whose commands could not be found. The process has been reaped.
func (p *claudeProc) recordLeft(native *NativeTools) error {
	if native == nil || !p.unlisted {
		return nil
	}
	for _, call := range p.natives {
		if call.allowed && call.state == "" {
			if err := native.Record(nativeRow(nativeLeft, call, "", nil)); err != nil {
				return fmt.Errorf("record native tool call: %w", err)
			}
		}
	}
	return nil
}

// nativeHooks make the CLI ask Stead before every tool call, also those that
// need no permission (PreToolUse), and once after all calls of a response,
// before it asks the model again (PostToolBatch). An open question holds it.
// The one gap: after a crash of the daemon the CLI can go on asking the model
// until the model stops calling tools; nothing it asks for runs; Stead does not
// count it. A call that was already allowed first runs to its end.
func nativeHooks() map[string]any {
	hooks := map[string]any{}
	for _, event := range []string{"PreToolUse", "PostToolBatch"} {
		hooks[event] = []any{map[string]any{"matcher": nil, "hookCallbackIds": []string{event}, "timeout": 86400}}
	}
	return hooks
}

// requesting is the start of a model request. A step has one; after tool calls
// it needs the answered PostToolBatch. The CLI accepts a hook that it does not
// know without a word, so this is where a version without it shows.
func (s *claudeSession) requesting() error {
	if s.native != nil && (s.unasked || s.messageID != "") {
		return fmt.Errorf("%w: the claude CLI (version %s) asked the model again without waiting for Stead; turn off the native tools of this conversation or use another claude CLI version", errNativeUnavailable, s.version)
	}
	return nil
}

// questionTimeout bounds the wait for the first question about a response
// with tool calls, which the CLI asks at once.
var questionTimeout = 60 * time.Second

// initialized fails when the CLI refused the hooks: nothing would hold it.
func (s *claudeSession) initialized(ev claudeEvent) error {
	var r struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	}
	if s.native == nil || ev.Type != "control_response" || json.Unmarshal(ev.Response, &r) != nil || r.RequestID != "stead-init" || r.Subtype == "success" {
		return nil
	}
	return fmt.Errorf("%w: the claude CLI refused to ask Stead about its tool calls", errNativeUnavailable)
}

// known reports a call ID of this response or of the last one's native calls.
func (s *claudeSession) known(id string) bool {
	return nativeCallByID(s.natives, id) != nil || nativeCallByID(s.open, id) != nil || slices.ContainsFunc(s.calls, func(call ToolCall) bool { return call.ID == id })
}

// holds reports that the CLI waits for an answer before it can ask the model
// again. A python_repl call always waits for its result.
func (s *claudeSession) holds() bool {
	return s.native == nil || len(s.calls) > 0 || len(s.hooks) > 0 || s.batch != nil
}

// nativeRowBytes bounds the input and the result kept per call; the live CLI
// session has them whole.
const nativeRowBytes = 8000

// The states of a call in history. Each line is true alone, so a call that a
// Stop or a crash cut off needs no repair.
const (
	nativeRequested = `requested (it has NOT run; it runs only after an "allowed" line for this call)`
	nativeRefused   = "refused (it did NOT run)"
	nativeAllowed   = `allowed (without a "finished" or "failed" line for this call its outcome is UNKNOWN: check before repeating it)`
	nativeFinished  = "finished"
	nativeFailed    = "failed"
	nativeUnasked   = "ran WITHOUT permission"
	nativeLeft      = "stopped (Stead could not list the processes that it started: its work may STILL BE RUNNING)"

	nativeMixed = "it was in one response with python_repl. Call it again in a response without python_repl if you still need it."
)

func nativeRow(state string, call *nativeCall, key string, value json.RawMessage) Message {
	fields := map[string]any{"call": call.id, "tool": call.tool}
	if len(value) > nativeRowBytes {
		fields[key] = strings.ToValidUTF8(string(value[:nativeRowBytes]), "") + fmt.Sprintf("... [%d bytes cut]", len(value)-nativeRowBytes)
	} else if len(value) > 0 {
		fields[key] = value
	}
	if call.refused != "" {
		fields["reason"] = call.refused
	}
	// One JSON line: nothing in a result can open a line of its own.
	data, _ := json.Marshal(fields)
	return Message{Role: "user", Text: "[host context] native tool " + state + ": " + string(data)}
}

// nativeCall is a call of a native tool in a model response.
type nativeCall struct {
	id, tool string
	input    json.RawMessage
	refused  string // why it must not run
	allowed  bool
	// The CLI refuses an invalid call by itself, without a hook, and tells the
	// model at once.
	state  string
	result json.RawMessage
}

// nativeRows are the rows of the response's native calls: requested, or
// refused when they must not run. The next step answers the CLI.
func (s *claudeSession) nativeRows() []Message {
	var rows []Message
	for _, call := range s.natives {
		if call.refused = s.native.refuses(call.tool, call.input); call.refused == "" && len(s.calls) > 0 {
			call.refused = nativeMixed
		}
		state := nativeRequested
		if call.refused != "" {
			state = nativeRefused
		}
		rows = append(rows, nativeRow(state, call, "input", call.input))
		if call.state != "" {
			rows = append(rows, nativeRow(call.state, call, "result", call.result))
		}
	}
	return rows
}

func (s *claudeSession) record(m Message) error {
	if err := s.native.Record(m); err != nil {
		return fmt.Errorf("record native tool call: %w", err)
	}
	s.rows = append(s.rows, m)
	return nil
}

func nativeCallByID(calls []*nativeCall, id string) *nativeCall {
	if i := slices.IndexFunc(calls, func(call *nativeCall) bool { return call.id == id }); i >= 0 {
		return calls[i]
	}
	return nil
}

// hook answers the CLI's question before a tool call. A call of the current
// response stays unanswered until the next step; one of the last response is
// allowed now, after that is in the history.
func (s *claudeSession) hook(ev claudeEvent) error {
	var req struct {
		Input struct {
			Event     string          `json:"hook_event_name"`
			Tool      string          `json:"tool_name"`
			ToolUseID string          `json:"tool_use_id"`
			AgentID   string          `json:"agent_id"`
			Input     json.RawMessage `json:"tool_input"`
		} `json:"input"`
	}
	if s.native == nil || json.Unmarshal(ev.Request, &req) != nil {
		return errors.New("provider failed (claude_cli_protocol): malformed hook request")
	}
	in := req.Input
	if in.AgentID != "" {
		return errors.New("provider failed (claude_cli_protocol): claude CLI runs an agent of its own")
	}
	switch {
	case in.Event == "PostToolBatch" && len(s.calls)+len(s.natives) > 0:
		s.batch = &ev // about this response: the next step answers
		return nil
	case in.Event == "PostToolBatch":
		output := map[string]string{"hookEventName": in.Event}
		if s.note != "" {
			output["additionalContext"] = s.note
		}
		s.unasked, s.note = false, ""
		return s.reply(ev.RequestID, map[string]any{"hookSpecificOutput": output})
	case in.Event != "PreToolUse":
		return errors.New("provider failed (claude_cli_protocol): unexpected hook " + in.Event)
	case in.Tool == claudeToolName:
		return s.reply(ev.RequestID, map[string]any{}) // can_use_tool follows
	}
	current := nativeCallByID(s.natives, in.ToolUseID)
	call := nativeCallByID(s.open, in.ToolUseID)
	if asked := cmp.Or(current, call); asked != nil && (asked.tool != in.Tool || asked.allowed) {
		return errors.New("provider failed (claude_cli_protocol): claude CLI asked about another call than the model's, or twice")
	}
	if current != nil {
		s.hooks = append(s.hooks, ev)
		return nil
	}
	switch {
	case call == nil:
		// Not a call of the model, so nobody would ever allow it.
		return s.decide(ev, "deny", "Stead: this call did not run. Only calls of the conversation's own model can.")
	case call.refused != "":
		return s.decide(ev, "deny", "Stead: this call did not run: "+call.refused)
	}
	// The history has the input of the model; the CLI runs this one.
	if s.native.refuses(in.Tool, in.Input) != "" {
		return errors.New("provider failed (claude_cli_protocol): claude CLI asked about another input than the model's")
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := s.record(nativeRow(nativeAllowed, call, "", nil)); err != nil {
		return err
	}
	call.allowed = true
	return s.decide(ev, "allow", "")
}

func (s *claudeSession) decide(ev claudeEvent, decision, reason string) error {
	return s.reply(ev.RequestID, map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason}})
}

// nativeResults takes the outcome of native calls from a user event of the CLI,
// which has what the model sees.
func (s *claudeSession) nativeResults(ev claudeEvent) error {
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Content   json.RawMessage `json:"content"`
	}
	// A user event can also carry plain text, which answers no call.
	if json.Unmarshal(ev.Message, &message) != nil || json.Unmarshal(message.Content, &blocks) != nil {
		return nil
	}
	for _, block := range blocks {
		state := nativeFinished
		if block.IsError {
			state = nativeFailed
		}
		if block.Type != "tool_result" {
			continue
		}
		call := nativeCallByID(s.natives, block.ToolUseID)
		current := call != nil
		if !current {
			call = nativeCallByID(s.open, block.ToolUseID)
		}
		switch {
		case call == nil:
		case !call.allowed && !block.IsError:
			// The CLI did not keep to its own protocol. The line keeps the call.
			return errors.Join(s.record(nativeRow(nativeUnasked, call, "result", resultText(block.Content))),
				fmt.Errorf("provider failed (claude_cli_protocol): claude CLI ran %s without permission", call.tool))
		case current:
			call.state, call.result = state, resultText(block.Content)
		case call.refused == "" && call.state == "":
			call.state = state
			if err := s.record(nativeRow(state, call, "result", resultText(block.Content))); err != nil {
				return err
			}
		}
	}
	return nil
}

// resultText keeps the text of a tool result and only the type of anything
// else, such as an image.
func resultText(content json.RawMessage) json.RawMessage {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return content
	}
	var texts []string
	for _, part := range parts {
		if part.Type != "text" {
			part.Text = "[" + part.Type + "]"
		}
		texts = append(texts, part.Text)
	}
	data, _ := json.Marshal(strings.Join(texts, "\n"))
	return data
}

// hasTools fails when the CLI does not offer a named built-in tool.
func (n *NativeTools) hasTools(offered []string) error {
	if n == nil {
		return nil
	}
	builtins, _ := splitNativeTools(n.Names)
	for _, name := range builtins {
		if !slices.Contains(offered, name) {
			return fmt.Errorf("%w: the claude CLI offers no tool %q in this account and version", errNativeUnavailable, name)
		}
	}
	return nil
}

var errControlRefused = errors.New("provider failed (claude_cli_protocol): claude CLI refused")

// request sends a control request and waits for its response.
func (s *claudeSession) request(request map[string]any, response any) error {
	answers, err := s.requests([]map[string]any{request})
	if err != nil {
		return err
	}
	if answers[0].refused {
		return fmt.Errorf("%w %v", errControlRefused, request["subtype"])
	}
	if response == nil || len(answers[0].response) == 0 {
		return nil
	}
	return json.Unmarshal(answers[0].response, response)
}

type controlAnswer struct {
	refused  bool
	response json.RawMessage
}

// requests sends control requests together and waits for all their answers.
func (s *claudeSession) requests(all []map[string]any) ([]controlAnswer, error) {
	answers, waiting := make([]controlAnswer, len(all)), map[string]int{}
	for i, request := range all {
		id := newSessionID()
		waiting[id] = i
		if err := s.send(map[string]any{"type": "control_request", "request_id": id, "request": request}); err != nil {
			return nil, err
		}
	}
	for len(waiting) > 0 {
		ev, err := s.next()
		if err != nil {
			return nil, err
		}
		switch ev.Type {
		case "control_request":
			if err = s.control(ev); err != nil {
				return nil, err
			}
		case "control_response":
			var r struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Response  json.RawMessage `json:"response"`
			}
			if json.Unmarshal(ev.Response, &r) != nil {
				continue
			}
			if i, ok := waiting[r.RequestID]; ok {
				answers[i] = controlAnswer{refused: r.Subtype != "success", response: r.Response}
				delete(waiting, r.RequestID)
			}
		}
	}
	return answers, nil
}

type claudeServer struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Config struct {
		Type string `json:"type"`
		URL  string `json:"url"`
		ID   string `json:"id"`
	} `json:"config"`
}

func (s *claudeSession) servers() ([]claudeServer, error) {
	var status struct {
		Servers []claudeServer `json:"mcpServers"`
	}
	err := s.request(map[string]any{"subtype": "mcp_status"}, &status)
	return status.Servers, err
}

const connectorTimeout = 60 * time.Second

// errNativeUnavailable is not a sign of a session that cannot be resumed.
var errNativeUnavailable = errors.New("provider failed (native_tool_unavailable)")

func connectorContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, connectorTimeout)
}

// connectorFailure tells a failure about tools and connectors from a CLI that
// exited, as one does that cannot resume its session.
func connectorFailure(ctx context.Context, err error) error {
	switch {
	case err == nil || errors.Is(err, errNativeUnavailable) || errors.Is(err, errClaudeExited) || errors.Is(ctx.Err(), context.Canceled):
		return err
	case ctx.Err() != nil:
		return fmt.Errorf("%w: the claude CLI did not answer about its tools and connectors within %v", errNativeUnavailable, connectorTimeout)
	}
	return fmt.Errorf("%w: %v", errNativeUnavailable, err)
}

// discover runs fn on a short-lived CLI that makes no model request.
func (c *ClaudeCLI) discover(ctx context.Context, kind string, fn func(*claudeSession) error) error {
	ctx, cancel := connectorContext(ctx)
	defer cancel()
	p, err := c.start(claudeConfig{model: claudeCLIModels[0].ID, discover: kind}, "", "", false)
	if err != nil {
		return err
	}
	defer p.reap()
	return connectorFailure(ctx, fn(&claudeSession{ctx: ctx, stdin: p.stdin, lines: p.lines}))
}

// accountServers returns the connectors of the owner's account once done
// accepts them or the CLI has them all. A process that sees none but the
// named ones (safe mode, strict MCP) cannot find them by name.
func (s *claudeSession) accountServers(done func([]claudeServer) bool) ([]claudeServer, error) {
	started := time.Now()
	for {
		all, err := s.servers()
		if err != nil {
			return nil, fmt.Errorf("list claude.ai connectors: %w", err)
		}
		pending := false
		connectors := slices.DeleteFunc(all, func(server claudeServer) bool {
			pending = pending || server.Status == "pending"
			return !strings.HasPrefix(server.Name, connectorPrefix) || server.Config.URL == ""
		})
		// The account's connectors arrive a moment after the start; an account
		// without any never shows one.
		if done(connectors) || !pending && (len(connectors) > 0 && time.Since(started) > time.Second || time.Since(started) > 5*time.Second) {
			return connectors, nil
		}
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// connectorConfigs are what mcp_set_servers needs to add the named connectors.
func (c *ClaudeCLI) connectorConfigs(ctx context.Context, names []string) (map[string]any, error) {
	if len(names) == 0 {
		return nil, nil
	}
	found := map[string]any{}
	err := c.discover(ctx, discoverConnectors, func(s *claudeSession) error {
		_, err := s.accountServers(func(servers []claudeServer) bool {
			for _, server := range servers {
				if slices.Contains(names, server.Name) {
					found[server.Name] = map[string]string{"type": server.Config.Type, "url": server.Config.URL, "id": server.Config.ID}
				}
			}
			return len(found) == len(names)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if found[name] == nil {
			return nil, fmt.Errorf("%w: the claude CLI knows no connector %q", errNativeUnavailable, name)
		}
	}
	return found, nil
}

// NativeConnector is a connector of the owner's claude.ai account.
type NativeConnector struct {
	Name string
	// SignIn is set while the owner has to sign in to the connector,
	// Unavailable when it does not connect for another reason.
	SignIn, Unavailable bool
}

const (
	discoverBuiltins   = "builtins"
	discoverConnectors = "connectors"
)

// OfferedTools asks the CLI, without a model request, for the built-in tools
// that NativeTools.Names can name. It takes about a second.
func (c *ClaudeCLI) OfferedTools(ctx context.Context) ([]string, error) {
	var names []string
	err := c.discover(ctx, discoverBuiltins, func(s *claudeSession) error {
		noQuery := false
		if err := s.send(claudeFrame{Type: "user", Message: claudeMessage{Role: "user", Content: []any{map[string]string{"type": "text", "text": "-"}}}, ShouldQuery: &noQuery}); err != nil {
			return err
		}
		ack, err := s.await()
		if err != nil {
			return err
		}
		if !s.acknowledged(ack) {
			return errors.New("provider failed (claude_cli_protocol): claude CLI did not list its tools without a model request")
		}
		names = slices.DeleteFunc(s.offered, func(name string) bool { return ValidateNativeTools([]string{name}) != nil })
		if len(names) == 0 {
			return errors.New("provider failed (claude_cli_protocol): claude CLI listed no tools")
		}
		return nil
	})
	return names, err
}

// OfferedConnectors asks the CLI, without a model request, for the connectors
// that NativeTools.Names can name. It takes several seconds: the CLI knows
// which ones need a sign-in only after it has tried them.
func (c *ClaudeCLI) OfferedConnectors(ctx context.Context) ([]NativeConnector, error) {
	list := []NativeConnector{}
	err := c.discover(ctx, discoverConnectors, func(s *claudeSession) error {
		servers, err := s.accountServers(func([]claudeServer) bool { return false })
		if err != nil {
			return err
		}
		if err = s.reconnect(servers); err != nil {
			return err
		}
		all, err := s.servers()
		if err != nil {
			return err
		}
		for _, server := range servers {
			status := ""
			if i := slices.IndexFunc(all, func(now claudeServer) bool { return now.Name == server.Name }); i >= 0 {
				status = all[i].Status
			}
			list = append(list, NativeConnector{Name: server.Name, SignIn: status == "needs-auth", Unavailable: status != "needs-auth" && status != "connected"})
		}
		return nil
	})
	return list, err
}

// reconnect tries the connectors that are not connected once more: the CLI
// can report one as signed out until then. The status after it is the answer.
func (s *claudeSession) reconnect(servers []claudeServer) error {
	var all []map[string]any
	for _, server := range servers {
		if server.Status != "connected" {
			all = append(all, map[string]any{"subtype": "mcp_reconnect", "serverName": server.Name})
		}
	}
	// A refusal means that the connector still needs its sign-in.
	_, err := s.requests(all)
	return err
}

// connect adds the connectors to a new process; the rest of the account's
// stay out.
func (s *claudeSession) connect(connectors map[string]any) error {
	if len(connectors) == 0 {
		return nil
	}
	run := s.ctx
	ctx, cancel := connectorContext(run)
	defer cancel()
	s.ctx = ctx
	defer func() { s.ctx = run }()
	return connectorFailure(ctx, s.addConnectors(connectors))
}

func (s *claudeSession) addConnectors(connectors map[string]any) error {
	servers := map[string]any{"stead": map[string]string{"type": "sdk", "name": "stead"}}
	for name, config := range connectors {
		servers[name] = config
	}
	if err := s.request(map[string]any{"subtype": "mcp_set_servers", "servers": servers}, nil); err != nil {
		return err
	}
	missing := func(status []claudeServer) string {
		for name := range connectors {
			if !slices.ContainsFunc(status, func(server claudeServer) bool { return server.Name == name && server.Status == "connected" }) {
				return name
			}
		}
		return ""
	}
	status, err := s.servers()
	if err != nil || missing(status) == "" {
		return err
	}
	if err = s.reconnect(slices.DeleteFunc(status, func(server claudeServer) bool { return connectors[server.Name] == nil })); err != nil {
		return err
	}
	if status, err = s.servers(); err != nil {
		return err
	}
	if name := missing(status); name != "" {
		state := "missing"
		if i := slices.IndexFunc(status, func(server claudeServer) bool { return server.Name == name }); i >= 0 {
			state = status[i].Status
		}
		if state == "needs-auth" {
			state = "needs a sign-in, on claude.ai or with /mcp in claude"
		}
		return fmt.Errorf("%w: connector %q is not connected: %s", errNativeUnavailable, name, state)
	}
	return nil
}

// waits reports a process with calls of its last response that the next step
// answers.
func (p *claudeProc) waits() bool { return len(p.pending) > 0 || len(p.natives) > 0 }

// asked reports a history that is exactly what the process has seen: nothing
// came between the native calls it waits with and this step. Only the newest
// row may have grown by a host note, which goes with the answer to the CLI.
func (p *claudeProc) asked(history []claudeMessage) (note string, ok bool) {
	last := len(p.seen) - 1
	if len(history) != len(p.seen) {
		return "", false
	}
	for i, m := range history[:last] {
		if encoded, _ := json.Marshal(m); !bytes.Equal(encoded, p.seen[i]) {
			return "", false
		}
	}
	var seen struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	m := history[last]
	if json.Unmarshal(p.seen[last], &seen) != nil || len(seen.Content) == 0 || len(m.Content) != len(seen.Content) {
		return "", false
	}
	at := len(m.Content) - 1
	block, isText := m.Content[at].(map[string]string)
	if !isText {
		return "", false
	}
	text := seen.Content[at].Text
	note, ok = strings.CutPrefix(block["text"], text)
	m.Content = append(slices.Clone(m.Content[:at]), map[string]string{"type": "text", "text": text})
	encoded, _ := json.Marshal(m)
	return strings.TrimSpace(note), ok && bytes.Equal(encoded, p.seen[last])
}
