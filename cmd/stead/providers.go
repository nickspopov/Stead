package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/provider"
)

// providers builds the model provider router: the Node bridge for API
// providers, the claude CLI for claude-cli and the agy CLI for agy. authFile may be empty for
// credential-free resolution.
func providers(c config, authFile string, bridgeEnv []string) (*provider.Router, *provider.ClaudeCLI, error) {
	configDir, err := claudeConfigDir(c.ClaudeConfigDir)
	if err != nil {
		return nil, nil, err
	}
	script := c.BridgeScript
	if script == "" {
		script = filepath.Join(c.Repository, "provider/bridge.mjs")
	}
	command := c.ClaudeCommand
	if command == "" {
		command = "claude"
	}
	claude := &provider.ClaudeCLI{Command: command, Env: provider.ClaudeCLIEnvironment(os.Environ()), ConfigDir: configDir}
	// agy reaches python_repl through this binary's hidden agy-mcp relay.
	self, _ := os.Executable()
	agyCommand := c.AgyCommand
	if agyCommand == "" {
		agyCommand = "agy"
	}
	agy := &provider.Agy{Command: agyCommand, Env: provider.AgyEnvironment(os.Environ()), MCPCommand: []string{self, "agy-mcp"}}
	bridge := &provider.Bridge{Node: c.Node, Script: script, AuthFile: authFile, Env: bridgeEnv}
	return &provider.Router{Bridge: bridge, Claude: claude, Agy: agy}, claude, nil
}

// claudeConfigDir is "" only when the field is absent. An unusable value is an
// error: the default directory may hold another account.
func claudeConfigDir(raw json.RawMessage) (string, error) {
	if raw == nil {
		return "", nil
	}
	var dir string
	if json.Unmarshal(raw, &dir) != nil || !filepath.IsAbs(dir) {
		return "", errors.New("config: claudeConfigDir must be a nonempty absolute path")
	}
	return dir, nil
}
