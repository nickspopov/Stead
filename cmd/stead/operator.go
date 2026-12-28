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
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/provider"
)

// operatorCommand handles explicit owner operations before the normal runtime.
// args excludes the executable name. Unrecognized top-level commands fall through.
func operatorCommand(args []string) (bool, error) {
	return operatorCommandIO(args, os.Stdin, os.Stdout, os.Stderr)
}

func operatorCommandIO(args []string, in io.Reader, out, diagnostic io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != "auth" {
		return false, nil
	}
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead auth login [--provider codex|anthropic] [--home PATH]\n       stead auth status [--home PATH] [--json]\nlogin starts interactive OAuth and saves it in this home's protected auth file;\nfor an agent under a host root (host.json) in the root's, which every agent of the host uses.\ncodex (default) uses a device code; anthropic (Claude Pro/Max) prints a browser URL and also accepts a pasted redirect URL or code.\nstatus checks local protected storage only; it does not verify account access.")
	}
	if len(args) == 1 {
		return true, errors.New("usage: stead auth login|status [--home PATH]")
	}
	if args[1] == "--help" || args[1] == "-h" {
		usage()
		return true, nil
	}
	if args[1] != "login" && args[1] != "status" {
		return true, fmt.Errorf("unknown auth command %q", args[1])
	}
	flags := flag.NewFlagSet("auth "+args[1], flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	loginProvider := "codex"
	var asJSON *bool
	if args[1] == "login" {
		flags.StringVar(&loginProvider, "provider", "codex", "codex or anthropic")
	} else {
		asJSON = flags.Bool("json", false, "print which logins are stored")
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return true, err
	}
	if flags.NArg() != 0 {
		return true, errors.New("unexpected auth command arguments")
	}
	label := map[string]string{"codex": "Codex", "anthropic": "Anthropic"}[loginProvider]
	if label == "" {
		return true, fmt.Errorf("unknown auth provider %q; use codex or anthropic", loginProvider)
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return true, err
	}
	// Resolve host aliases (macOS /var etc.) once, but refuse a linked auth
	// directory or file. The explicit home is never used to discover other apps.
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return true, err
	}
	// An agent under a host root runs with the root's logins and host.json's
	// executables (stead host); a single home with its own.
	base, configFile := absolute, "config.json"
	if root, hosted := hostedRoot(absolute); hosted {
		base, configFile = root, "host.json"
	}
	data, err := os.ReadFile(filepath.Join(base, configFile))
	if err != nil {
		return true, err
	}
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return true, errors.New("invalid home configuration")
	}
	authFile, err := providerAuthFile(base)
	if err != nil {
		return true, err
	}
	authDir := filepath.Dir(authFile)
	if args[1] == "status" {
		stored, err := storedProviders(authDir, authFile)
		if err != nil {
			return true, err
		}
		if *asJSON {
			return true, json.NewEncoder(out).Encode(map[string]bool{"codex": stored["codex"], "anthropic": stored["anthropic"]})
		}
		fmt.Fprintln(out, "Auth file:", authFile)
		for _, p := range []struct{ key, label, missing string }{
			{"codex", "Codex", "Run stead auth login [--home PATH]."},
			{"anthropic", "Anthropic", "Run stead auth login --provider anthropic [--home PATH]; otherwise ANTHROPIC_API_KEY (API billing) is used if set for the Stead process."},
		} {
			if stored[p.key] {
				fmt.Fprintf(out, "%s: stored login present in the protected auth file. Account access and token validity are not verified.\n", p.label)
			} else {
				fmt.Fprintf(out, "%s: not logged in. %s\n", p.label, p.missing)
			}
		}
		var claude *provider.ClaudeCLI
		var status provider.ClaudeCLIStatus
		if base != absolute {
			c.ClaudeConfigDir, err = agentClaudeConfigDir(absolute)
		}
		if err == nil {
			_, claude, err = providers(c, "", nil)
		}
		if err == nil {
			status, err = claude.Status(context.Background())
		}
		switch {
		case err != nil:
			fmt.Fprintf(out, "Claude CLI: unavailable (%v)\n", err)
		case !status.LoggedIn:
			fmt.Fprintf(out, "Claude CLI %s: not logged in. To log in, %s.\n", status.Version, claude.LoginHint())
		default:
			fmt.Fprintf(out, "Claude CLI %s: logged in (%s, %s).", status.Version, status.AuthMethod, status.SubscriptionType)
			if !status.Tested {
				fmt.Fprintf(out, " Warning: Stead history replay is tested only with claude %s.", provider.ClaudeCLITestedVersion)
			}
			fmt.Fprintln(out)
		}
		return true, nil
	}
	if err = bundledRuntime(c.Repository, &c.Python, &c.Node); err != nil {
		return true, err
	}
	if c.Node == "" || c.Repository == "" || !filepath.IsAbs(c.Repository) {
		return true, errors.New("login requires configured Node executable and absolute repository path")
	}
	if err = prepareAuthFile(authFile); err != nil {
		return true, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd := exec.CommandContext(ctx, c.Node, filepath.Join(c.Repository, "provider", "login.mjs"), "--provider", loginProvider, "--auth-file", authFile)
	cmd.Env = operatorLoginEnvironment(c.Python)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = diagnostic
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, fmt.Errorf("%s login failed: %w", label, err)
	}
	return true, nil
}

// agentClaudeConfigDir reads the one provider setting that a hosted agent keeps
// in its own config.json.
func agentClaudeConfigDir(home string) (json.RawMessage, error) {
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return nil, err
	}
	var c config
	if json.Unmarshal(data, &c) != nil {
		return nil, errors.New("invalid agent configuration")
	}
	return c.ClaudeConfigDir, nil
}

// prepareAuthFile creates the private directory of a login and refuses an unsafe one.
func prepareAuthFile(authFile string) error {
	authDir := filepath.Dir(authFile)
	if err := os.Mkdir(authDir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := privateAuthPath(authDir, true); err != nil {
		return err
	}
	if _, err := os.Lstat(authFile); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return privateAuthPath(authFile, false)
}

// storedProviders reports which provider keys the protected auth file holds,
// without reading or returning credential values.
func storedProviders(authDir, authFile string) (map[string]bool, error) {
	stored := map[string]bool{}
	if _, err := os.Lstat(authDir); os.IsNotExist(err) {
		return stored, nil
	}
	if err := privateAuthPath(authDir, true); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(authFile); os.IsNotExist(err) {
		return stored, nil
	}
	if err := privateAuthPath(authFile, false); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(authFile)
	if err != nil {
		return nil, err
	}
	var file map[string]json.RawMessage
	if err = json.Unmarshal(data, &file); err != nil || string(file["version"]) != "1" {
		return nil, errors.New("auth file is not a version 1 provider auth file")
	}
	for key, value := range file {
		if key != "version" && string(value) != "null" {
			stored[key] = true
		}
	}
	return stored, nil
}

// providerAuthFile is $STEAD_AUTH_FILE, else <base>/auth/providers.json. Several
// roots may name the same file: the bridge serializes refresh under <file>.lock.
func providerAuthFile(base string) (string, error) {
	path := os.Getenv("STEAD_AUTH_FILE")
	if path == "" {
		return filepath.Join(base, "auth", "providers.json"), nil
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("STEAD_AUTH_FILE must be an absolute path, got %q", path)
	}
	return path, nil
}

func privateAuthPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	expected := os.FileMode(0600)
	if directory {
		expected = 0700
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() != directory || (!directory && !info.Mode().IsRegular()) || info.Mode().Perm() != expected || !ok || int(owner.Uid) != os.Getuid() {
		return errors.New("auth storage must be current-owner private directory 0700 and regular file 0600; symlinks are not allowed")
	}
	return nil
}

func operatorLoginEnvironment(python string) []string {
	allowed := map[string]bool{"PATH": true, "LANG": true, "LC_ALL": true, "TMPDIR": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true}
	env := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if allowed[key] {
			env = append(env, entry)
		}
	}
	if python != "" {
		env = append(env, "STEAD_AUTH_LOCK_PYTHON="+python)
	}
	return env
}
