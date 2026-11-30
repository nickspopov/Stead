package main

import (
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/provider"
)

// providers builds the model provider router: the Node bridge for API
// providers and the claude CLI for claude-cli. authFile may be empty for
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
	bridge := &provider.Bridge{Node: c.Node, Script: script, AuthFile: authFile, Env: bridgeEnv}
	return &provider.Router{Bridge: bridge, Claude: claude, ContextWindows: c.ContextWindows}, claude
}
