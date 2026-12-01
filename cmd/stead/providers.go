package main

import (
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/provider"
)

// providers builds the model provider router: the Node bridge for API
// providers, the claude CLI for claude-cli and the agy CLI for agy. authFile may be empty for
// credential-free resolution.
func providers(c config, authFile string, bridgeEnv []string) (*provider.Router, *provider.ClaudeCLI) {
	script := c.BridgeScript
	if script == "" {
		script = filepath.Join(c.Repository, "provider/bridge.mjs")
	}
	command := c.ClaudeCommand
	if command == "" {
		command = "claude"
	}
	claude := &provider.ClaudeCLI{Command: command, Env: provider.ClaudeCLIEnvironment(os.Environ())}
	// agy reaches python_repl through this binary's hidden agy-mcp relay.
	self, _ := os.Executable()
	agyCommand := c.AgyCommand
	if agyCommand == "" {
		agyCommand = "agy"
	}
	agy := &provider.Agy{Command: agyCommand, Env: provider.AgyEnvironment(os.Environ()), MCPCommand: []string{self, "agy-mcp"}}
	bridge := &provider.Bridge{Node: c.Node, Script: script, AuthFile: authFile, Env: bridgeEnv}
	return &provider.Router{Bridge: bridge, Claude: claude, Agy: agy, ContextWindows: c.ContextWindows}, claude
}
