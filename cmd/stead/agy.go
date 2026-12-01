package main

import (
	"errors"
	"os"

	"github.com/nickspopov/stead/internal/provider"
)

// runAgyMCP is the hidden MCP server agy starts for the agy provider: it relays
// agy's stdio to the provider's socket.
func runAgyMCP(args []string) error {
	if len(args) != 2 || args[0] != "--socket" {
		return errors.New("agy-mcp requires --socket PATH")
	}
	return provider.AgyMCPRelay(args[1], os.Stdin, os.Stdout)
}
