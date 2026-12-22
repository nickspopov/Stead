package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Interpreters inside a self-contained release (scripts/build-release).
const (
	bundledPython = "runtime/python/bin/python3.13"
	bundledNode   = "runtime/node/bin/node"
)

// bundledRuntime fills an unset python or node with the one inside repository,
// so that an update, which changes only repository, moves them too.
func bundledRuntime(repository string, python, node *string) error {
	if repository == "" {
		return nil
	}
	for _, r := range []struct {
		name, path string
		value      *string
	}{{"python", bundledPython, python}, {"node", bundledNode, node}} {
		if *r.value != "" {
			continue
		}
		path := filepath.Join(repository, r.path)
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("%q is not configured, and the release has no %s", r.name, path)
		}
		*r.value = path
	}
	return nil
}

// readHostConfig reads <root>/host.json with its interpreters filled in.
func readHostConfig(root string) (hostConfig, error) {
	var h hostConfig
	data, err := os.ReadFile(filepath.Join(root, "host.json"))
	if err != nil {
		return h, fmt.Errorf("host configuration: %w", err)
	}
	if err = json.Unmarshal(data, &h); err != nil {
		return h, fmt.Errorf("host.json: %w", err)
	}
	if h.Repository == "" {
		return h, errors.New("host.json: repository is required")
	}
	if err = bundledRuntime(h.Repository, &h.Python, &h.Node); err != nil {
		return h, fmt.Errorf("host.json: %w", err)
	}
	return h, nil
}

// apply gives a profile the installation fields of its host.
func (h hostConfig) apply(c *config) {
	c.Python, c.Node, c.Repository = h.Python, h.Node, h.Repository
	c.BridgeScript, c.ClaudeCommand, c.AgyCommand = h.BridgeScript, h.ClaudeCommand, h.AgyCommand
}

// applyInstallation completes the config.json of home for a command that runs
// outside the host. An agent under a host root uses host.json, as in stead host.
func applyInstallation(home string, c *config) error {
	if root, hosted := hostedRoot(home); hosted {
		h, err := readHostConfig(root)
		if err != nil {
			return err
		}
		h.apply(c)
		return nil
	}
	return bundledRuntime(c.Repository, &c.Python, &c.Node)
}

// runSteadService runs the release's scripts/stead-service with its Python.
func runSteadService(python, repository string, out, diagnostic io.Writer, args ...string) error {
	script := filepath.Join(repository, "scripts", "stead-service")
	command := exec.CommandContext(context.Background(), python, append([]string{script}, args...)...)
	command.Stdout, command.Stderr = out, diagnostic
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", script, strings.Join(args, " "), err)
	}
	return nil
}

const hostUsage = `Usage: stead host [--root ROOT]                           run every agent of the root in the foreground
       stead host start|stop|restart|uninstall [--root ROOT]
                                                      control the root's background service
ROOT defaults to $STEAD_ROOT, else ~/.stead. uninstall stops the service and removes its login item;
the root with its agents, memory and history stays.`

// hostServiceCommand controls the background service of a host root.
func hostServiceCommand(action string, args []string, out, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("host "+action, flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = func() { fmt.Fprintln(diagnostic, hostUsage) }
	root := flags.String("root", defaultRoot(), "Stead root")
	if err := parseHome(flags, args, root); err != nil {
		return err
	}
	h, err := readHostConfig(*root)
	if err != nil {
		return err
	}
	return runSteadService(h.Python, h.Repository, out, diagnostic, action, "--root", *root)
}
