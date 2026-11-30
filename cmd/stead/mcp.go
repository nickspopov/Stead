package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/service"
)

// mcpCommand handles owner-only MCP administration. args excludes "stead mcp".
// Dispatch before acquiring the regular runtime home lock: login owns that lock
// itself, while metadata inspection is read-only and can run beside the daemon.
func mcpCommand(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcpCommandIO(ctx, args, os.Stdout, os.Stderr, func(raw string) error { return mcpOpenBrowser(ctx, raw) })
}

func mcpCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer, open func(string) error) error {
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead mcp list|status|config|validate|login [--home PATH] [--server ID] [--device]\nlist/status/config inspect safe local configuration only; they do not verify remote access.\nlogin requires --server ID and an idle home, opens the owner browser, and stores credentials privately.")
	}
	if len(args) == 0 {
		return errors.New("usage: stead mcp list|status|config|validate|login [--home PATH] [--server ID]")
	}
	action := args[0]
	if action == "-h" || action == "--help" {
		usage()
		return nil
	}
	switch action {
	case "list", "status", "config", "validate", "login":
	default:
		return fmt.Errorf("unknown MCP command %q", action)
	}
	flags := flag.NewFlagSet("mcp "+action, flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	server := flags.String("server", "", "configured MCP connection ID")
	device := flags.Bool("device", false, "explicit owner device-code OAuth login")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected MCP command arguments")
	}
	if *device && action != "login" {
		return errors.New("--device is supported only for MCP login")
	}
	if action == "login" && *server == "" {
		return errors.New("MCP login requires --server ID")
	}
	if action == "validate" && *server != "" {
		return errors.New("MCP validate checks all configured connections; omit --server")
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(absolute, "config.json"))
	if err != nil {
		return errors.New("MCP administration requires an initialized --home")
	}
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return errors.New("invalid home configuration")
	}
	manager := mcp.New(absolute)
	defer manager.Close()
	if action == "login" {
		owner, err := service.Acquire(absolute)
		if err != nil {
			if errors.Is(err, service.ErrOwned) {
				return errors.New("MCP login requires an idle home; stop its runtime first to avoid concurrent credential updates")
			}
			return err
		}
		defer owner.Close()
		// The manager owns OAuth, callback validation, config/credential policy and
		// credential persistence. Do not duplicate them in the CLI or model APIs.
		if *device {
			err = manager.LoginDevice(ctx, *server, func(prompt mcp.DevicePrompt) error {
				return mcpPresentDevice(prompt, out, diagnostic, open)
			})
		} else {
			err = manager.Login(ctx, *server, open)
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "MCP login completed; protected credentials saved. Runtime connection access is verified separately.")
		return nil
	}
	if action == "validate" {
		if _, err = manager.ListPlugins(ctx, "", 1, ""); err != nil {
			return err
		}
		fmt.Fprintln(out, "MCP configuration valid. Missing mcp.json means no configured connections. Credentials and remote access were not verified.")
		return nil
	}
	// Catalog metadata does not read credential contents or initiate handshakes.
	// This intentionally omits raw endpoints, command arguments and environment.
	// Those may contain owner mistakes such as an inline token.
	plugins := []mcp.Plugin{}
	cursor := ""
	for {
		page, err := manager.ListPlugins(ctx, "", 100, cursor)
		if err != nil {
			return err
		}
		for _, p := range page.Plugins {
			if *server == "" || p.ID == *server {
				plugins = append(plugins, p)
			}
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if *server != "" && len(plugins) == 0 {
		return errors.New("unknown configured MCP server")
	}
	return json.NewEncoder(out).Encode(struct {
		Scope    string       `json:"scope"`
		Verified bool         `json:"remoteVerified"`
		Plugins  []mcp.Plugin `json:"plugins"`
	}{Scope: "owner_configured", Verified: false, Plugins: plugins})
}

// Browser arguments are passed directly, never through a shell. The URL is not
// echoed, included in errors, or sent to model-visible output.
func mcpBrowserCommand(goos, raw string) (string, []string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))) {
		return "", nil, errors.New("unsafe MCP authorization URL")
	}
	switch goos {
	case "darwin":
		return "/usr/bin/open", []string{raw}, nil
	case "linux":
		return "xdg-open", []string{raw}, nil
	default:
		return "", nil, errors.New("MCP browser login is supported on macOS and Linux")
	}
}
func mcpOpenBrowser(ctx context.Context, raw string) error {
	command, args, err := mcpBrowserCommand(runtime.GOOS, raw)
	if err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		if _, err = exec.LookPath(command); err != nil || os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return mcpShowURL(raw, os.Stderr)
		}
	}
	cmd := exec.CommandContext(ctx, command, args...)
	// Give the native launcher desktop settings, not arbitrary service secrets.
	allowed := map[string]bool{"PATH": true, "HOME": true, "LANG": true, "LC_ALL": true, "TMPDIR": true, "DISPLAY": true, "WAYLAND_DISPLAY": true, "XDG_RUNTIME_DIR": true, "XDG_CURRENT_DESKTOP": true, "DBUS_SESSION_BUS_ADDRESS": true}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if allowed[key] {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err = cmd.Run(); err != nil {
		return errors.New("cannot open MCP authorization in the owner browser")
	}
	return nil
}

// mcpShowURL shows the authorization URL on a headless machine, only to an
// interactive owner terminal: a program capturing the output gets an error.
func mcpShowURL(raw string, terminal *os.File) error {
	if !isTerminal(terminal) {
		fmt.Fprintln(terminal, "No browser launcher or display: run stead mcp login from a terminal to see the authorization URL, or use --device.")
		return errors.New("no browser launcher or display")
	}
	_, err := fmt.Fprintf(terminal, "No browser launcher or display. Open this URL in a browser; its callback goes to 127.0.0.1 on this machine (forward the port with ssh -L from another computer):\n%s\n", raw)
	return err
}

// Only the explicitly safe owner prompt fields are displayed. Browser launch
// failure is not consent failure: the owner can still use the URI/code manually.
func mcpPresentDevice(prompt mcp.DevicePrompt, out, diagnostic io.Writer, open func(string) error) error {
	if _, err := fmt.Fprintf(out, "MCP device login: open %s and enter code %s.\n", prompt.VerificationURI, prompt.UserCode); err != nil {
		return errors.New("cannot display owner device login instructions")
	}
	if open == nil {
		return nil
	}
	uri := prompt.VerificationURIComplete
	if uri == "" {
		uri = prompt.VerificationURI
	}
	if err := open(uri); err != nil {
		fmt.Fprintln(diagnostic, "Browser could not be opened. Use the displayed verification URI and code manually.")
	}
	return nil
}
