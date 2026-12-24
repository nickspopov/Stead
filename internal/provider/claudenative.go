package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// NativeTools are tools of the claude CLI that it runs itself beside
// python_repl. One Complete then spans several model responses: only a
// python_repl call or the final answer ends it.
type NativeTools struct {
	// Names are the CLI's own: a built-in tool ("Artifact", "WebSearch") or a
	// connector of the owner's account ("claude.ai Gmail").
	Names []string
	// Record appends a row to the conversation's history: the model's text
	// before native calls, and one row before and one after each call.
	Record func(Message) error
	// Used reports the usage of a response that made only native calls.
	Used func(Usage)
}

const connectorPrefix = "claude.ai "

var builtinTool = regexp.MustCompile(`^[A-Z][A-Za-z]*$`)

// ValidateNativeTools checks the form of the names; whether the CLI has them
// is known only when it runs.
func ValidateNativeTools(names []string) error {
	for _, name := range names {
		if !builtinTool.MatchString(name) && (!strings.HasPrefix(name, connectorPrefix) || strings.TrimSpace(name) != name) {
			return fmt.Errorf("native_tools: %q is neither a claude CLI tool such as \"Artifact\" nor a connector such as \"claude.ai Gmail\"", name)
		}
	}
	return nil
}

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
	if !n.allows(tool) {
		return "Stead: this tool is not among the native_tools of this conversation."
	}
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
		env = []string{"CLAUDE_CODE_ARTIFACT=1"}
	}
	// Without it Artifact publishes files only from the CLI's own directory.
	args = append(args, "--add-dir", "/")
	return strings.Join(builtins, ","), args, env
}

// nativeHooks make the CLI ask Stead before every tool call, also those that
// need no permission. A call held behind python_repl waits as long as that runs.
func nativeHooks() map[string]any {
	return map[string]any{"PreToolUse": []any{map[string]any{"matcher": nil, "hookCallbackIds": []string{"PreToolUse"}, "timeout": 86400}}}
}

// nativeRowBytes bounds the input and the result kept per call; the live CLI
// session has them whole.
const nativeRowBytes = 8000

func nativeRow(state, call, tool, key string, value json.RawMessage) Message {
	var shown any = value
	if len(value) == 0 {
		shown = nil
	} else if len(value) > nativeRowBytes {
		shown = strings.ToValidUTF8(string(value[:nativeRowBytes]), "") + fmt.Sprintf("... [%d bytes cut]", len(value)-nativeRowBytes)
	}
	// One JSON line: nothing in a result can open a line of its own.
	data, _ := json.Marshal(map[string]any{"call": call, "tool": tool, key: shown})
	return Message{Role: "user", Text: "[host context] native tool " + state + ": " + string(data)}
}

func (s *claudeSession) record(m Message) error {
	if err := s.native.Record(m); err != nil {
		return fmt.Errorf("record native tool call: %w", err)
	}
	s.rows = append(s.rows, m)
	return nil
}

// flush records the text the response has so far, ahead of its native calls.
func (s *claudeSession) flush() error {
	text := blocksText(s.blocks)
	s.blocks = nil
	if text == "" {
		return nil
	}
	return s.record(Message{Role: "assistant", Text: text})
}

// nativeResponse ends a response that made only native calls; the CLI
// continues with the next one.
func (s *claudeSession) nativeResponse() error {
	if u := s.usage.result(); u != nil {
		s.native.Used(*u)
	}
	s.messageID, s.stopReason, s.usage = "", "", nil
	return s.flush()
}

// hook answers a tool hook. A call is recorded before it may run, so an
// interrupted one stays visible.
func (s *claudeSession) hook(ev claudeEvent) error {
	var req struct {
		Input struct {
			Event     string          `json:"hook_event_name"`
			Tool      string          `json:"tool_name"`
			ToolUseID string          `json:"tool_use_id"`
			Input     json.RawMessage `json:"tool_input"`
		} `json:"input"`
	}
	if s.native == nil || json.Unmarshal(ev.Request, &req) != nil {
		return errors.New("provider failed (claude_cli_protocol): malformed hook request")
	}
	in := req.Input
	if in.Tool == claudeToolName {
		return s.reply(ev.RequestID, map[string]any{})
	}
	switch in.Event {
	case "PreToolUse":
		reason := s.native.refuses(in.Tool, in.Input)
		state, decision := "started (without a finished or failed line its outcome is unknown: check before repeating it)", "allow"
		if reason != "" {
			state, decision = "refused", "deny"
		}
		if err := s.record(nativeRow(state, in.ToolUseID, in.Tool, "input", in.Input)); err != nil {
			return err
		}
		if reason == "" {
			s.running[in.ToolUseID] = in.Tool
		}
		return s.reply(ev.RequestID, map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": in.Event, "permissionDecision": decision, "permissionDecisionReason": reason}})
	}
	return errors.New("provider failed (claude_cli_protocol): unexpected hook " + in.Event)
}

// nativeResults records the outcome of the native calls answered by a user event of
// the CLI. The tool result is what the model sees; a call can fail after its
// hook without any other sign.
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
		tool, ok := s.running[block.ToolUseID]
		if block.Type != "tool_result" || !ok {
			continue
		}
		state := "finished"
		if block.IsError {
			state = "failed"
		}
		if err := s.record(nativeRow(state, block.ToolUseID, tool, "result", resultText(block.Content))); err != nil {
			return err
		}
		delete(s.running, block.ToolUseID)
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
func (n *NativeTools) hasTools(ev claudeEvent) error {
	if n == nil {
		return nil
	}
	var offered []string
	_ = json.Unmarshal(ev.Tools, &offered)
	builtins, _ := splitNativeTools(n.Names)
	for _, name := range builtins {
		if !slices.Contains(offered, name) {
			return fmt.Errorf("provider failed (native_tool_unavailable): the claude CLI offers no tool %q in this account and version", name)
		}
	}
	return nil
}

// request sends a control request and waits for its response.
func (s *claudeSession) request(request map[string]any, response any) error {
	id := newSessionID()
	if err := s.send(map[string]any{"type": "control_request", "request_id": id, "request": request}); err != nil {
		return err
	}
	for {
		ev, err := s.next()
		if err != nil {
			return err
		}
		switch ev.Type {
		case "control_request":
			if err = s.control(ev); err != nil {
				return err
			}
		case "control_response":
			var r struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Response  json.RawMessage `json:"response"`
			}
			if json.Unmarshal(ev.Response, &r) != nil || r.RequestID != id {
				continue
			}
			if r.Subtype != "success" {
				return fmt.Errorf("provider failed (claude_cli_protocol): claude CLI refused %v", request["subtype"])
			}
			if response == nil || len(r.Response) == 0 {
				return nil
			}
			return json.Unmarshal(r.Response, response)
		}
	}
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

// connectorConfigs asks a short-lived CLI, which makes no model request, for
// the account's connectors: a process that sees none but the named ones
// (safe mode, strict MCP) cannot find them by name.
func (c *ClaudeCLI) connectorConfigs(ctx context.Context, cfg claudeConfig, names []string) (map[string]any, error) {
	if len(names) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, connectorTimeout)
	defer cancel()
	p, err := c.start(claudeConfig{model: cfg.model, discover: true}, "", "", false)
	if err != nil {
		return nil, err
	}
	defer p.reap()
	s := &claudeSession{ctx: ctx, stdin: p.stdin, lines: p.lines}
	for {
		servers, err := s.servers()
		if err != nil {
			return nil, fmt.Errorf("list claude.ai connectors: %w", err)
		}
		found, pending := map[string]any{}, false
		for _, server := range servers {
			pending = pending || server.Status == "pending"
			if slices.Contains(names, server.Name) && server.Config.URL != "" {
				found[server.Name] = map[string]string{"type": server.Config.Type, "url": server.Config.URL, "id": server.Config.ID}
			}
		}
		if len(found) == len(names) {
			return found, nil
		}
		// The account's connectors arrive a moment after the start.
		if missing := slices.IndexFunc(names, func(name string) bool { return found[name] == nil }); !pending && time.Since(p.started) > 10*time.Second {
			return nil, fmt.Errorf("provider failed (native_tool_unavailable): the claude CLI knows no connector %q", names[missing])
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// connect adds the connectors to a new process; the rest of the account's
// stay out.
func (s *claudeSession) connect(connectors map[string]any) error {
	if len(connectors) == 0 {
		return nil
	}
	run := s.ctx
	ctx, cancel := context.WithTimeout(run, connectorTimeout)
	defer cancel()
	s.ctx = ctx
	defer func() { s.ctx = run }()
	servers := map[string]any{"stead": map[string]string{"type": "sdk", "name": "stead"}}
	for name, config := range connectors {
		servers[name] = config
	}
	if err := s.request(map[string]any{"subtype": "mcp_set_servers", "servers": servers}, nil); err != nil {
		return err
	}
	for retried := false; ; retried = true {
		status, err := s.servers()
		if err != nil {
			return err
		}
		failed := ""
		for name := range connectors {
			if !slices.ContainsFunc(status, func(server claudeServer) bool { return server.Name == name && server.Status == "connected" }) {
				failed = name
				// The CLI can report a connector as signed out until it reconnects.
				if !retried {
					_ = s.request(map[string]any{"subtype": "mcp_reconnect", "serverName": name}, nil)
				}
			}
		}
		if failed == "" {
			return nil
		}
		if retried {
			return fmt.Errorf("provider failed (native_tool_unavailable): connector %q is not connected; the owner signs in to it on claude.ai or with /mcp in claude", failed)
		}
	}
}
