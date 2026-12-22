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

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/skills"
)

// skillsCommand is owner-only administration; no model capability calls it.
func skillsCommand(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return skillsCommandIO(ctx, args, os.Stdout, os.Stderr, runSkillUV)
}

type skillUVRunner func(context.Context, string, []string, string, []string) error

func skillsCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer, run skillUVRunner) error {
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead skills install [--home PATH] --name NAME\nExplicitly install one configured Python skill into the agent home's .venv. Stop the runtime first. Trusted build code runs as the owner; dependency installation is never automatic.")
	}
	if len(args) == 0 {
		return errors.New("usage: stead skills install [--home PATH] --name NAME")
	}
	if args[0] == "--help" || args[0] == "-h" {
		usage()
		return nil
	}
	if args[0] != "install" {
		return errors.New("unknown skills command; expected install")
	}
	flags := flag.NewFlagSet("skills install", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	name := flags.String("name", "", "configured Python skill name (required)")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *home == "" || *name == "" {
		return errors.New("skills install requires --name NAME, with no positional arguments")
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return errors.New("skills install requires an initialized --home")
	}
	data, err := os.ReadFile(filepath.Join(absolute, "config.json"))
	if err != nil {
		return errors.New("skills install requires an initialized --home")
	}
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return errors.New("invalid home configuration")
	}
	if err = applyInstallation(absolute, &c); err != nil {
		return err
	}
	owner, err := service.Acquire(absolute)
	if err != nil {
		if errors.Is(err, service.ErrOwned) {
			return errors.New("skills install requires an idle home; stop its runtime first")
		}
		return err
	}
	defer owner.Close()
	manager, err := skills.New(skills.Config{AgentHome: absolute, ProjectPaths: c.ProjectSkillPaths, ConfigPaths: c.SkillPaths})
	if err != nil {
		return err
	}
	catalog, err := manager.Discover()
	if err != nil {
		return err
	}
	var selected *skills.PythonModule
	for _, item := range catalog.OwnerPythonModules() {
		if item.Name == *name {
			candidate := item
			selected = &candidate
			break
		}
	}
	if selected == nil {
		return errors.New("no validated configured Python skill with that name")
	}
	uv, err := exec.LookPath("uv")
	if err != nil {
		return errors.New("uv is required for explicit skill installation; no dependency installer was run")
	}
	if run == nil {
		run = runSkillUV
	}
	venv := filepath.Join(absolute, ".venv")
	fresh := false
	if _, err = os.Lstat(venv); errors.Is(err, os.ErrNotExist) {
		if err = os.Mkdir(venv, 0700); err != nil {
			return err
		}
		fresh = true
	} else if err != nil {
		return err
	}
	success := false
	defer func() {
		if fresh && !success {
			_ = os.RemoveAll(venv)
		}
	}()
	python := filepath.Join(venv, "bin", "python")
	if !fresh {
		if _, err = skillPython(absolute, c.Python); err != nil {
			return err
		}
	}
	// HOME and uv caches are isolated so ambient auth/config cannot be consumed.
	// Builds remain trusted owner code, not a filesystem or network sandbox.
	scratch, err := os.MkdirTemp(absolute, ".skill-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	env := skillInstallEnvironment(scratch)
	prefix := []string{"--no-config", "--no-cache", "--no-python-downloads"}
	if fresh {
		base := c.Python
		if base == "" {
			base = "python3"
		}
		argv := append(append([]string{}, prefix...), "venv", "--python", base, venv)
		if err = run(ctx, uv, argv, scratch, env); err != nil {
			return errors.New("cannot create the agent project .venv; installer output withheld because build logs can contain credentials")
		}
	}
	argv := append(append([]string{}, prefix...), "pip", "install", "--python", python, "--keyring-provider", "disabled", "--no-sources", "--editable", selected.Directory)
	if err = run(ctx, uv, argv, scratch, env); err != nil {
		return errors.New("skill dependency installation failed; review the selected pyproject.toml and declared dependencies (installer output withheld to protect credentials)")
	}
	if _, err = skillPython(absolute, c.Python); err != nil {
		return err
	}
	success = true
	fmt.Fprintln(out, "Installed configured skill dependencies into the agent project .venv. Start a new runtime to use the environment; existing kernels were not changed.")
	return nil
}

func runSkillUV(ctx context.Context, executable string, args []string, directory string, environment []string) error {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = directory
	cmd.Env = environment
	// Dependency metadata and build output may include credentials or private URLs.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func skillInstallEnvironment(home string) []string {
	env := []string{"HOME=" + home, "UV_NO_CONFIG=1", "UV_KEYRING_PROVIDER=disabled", "UV_PYTHON_DOWNLOADS=never", "PYTHONNOUSERSITE=1"}
	allowed := map[string]bool{"PATH": true, "LANG": true, "LC_ALL": true, "TMPDIR": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if allowed[key] {
			env = append(env, entry)
		}
	}
	return env
}

// skillPython selects only this agent project's existing managed environment.
// The root runtime calls this before launching workers. No install or discovery.
func skillPython(home, fallback string) (string, error) {
	venv := filepath.Join(home, ".venv")
	info, err := os.Lstat(venv)
	if errors.Is(err, os.ErrNotExist) {
		return fallback, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("agent project .venv must be a directory, not a symlink")
	}
	cfg := filepath.Join(venv, "pyvenv.cfg")
	info, err = os.Lstat(cfg)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("agent project .venv is incomplete; recreate it explicitly before skill installation")
	}
	content, err := os.ReadFile(cfg)
	if err != nil {
		return "", errors.New("cannot read agent project .venv configuration")
	}
	isolated := false
	for _, line := range strings.Split(string(content), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == "include-system-site-packages" {
			isolated = strings.TrimSpace(value) == "false"
		}
	}
	if !isolated {
		return "", errors.New("agent project .venv must disable system site packages")
	}
	bin := filepath.Join(venv, "bin")
	info, err = os.Lstat(bin)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("agent project .venv bin must be a real directory")
	}
	python := filepath.Join(bin, "python")
	// uv normally links this interpreter to its managed CPython, so the final
	// executable may be a symlink; the environment directories themselves may not.
	info, err = os.Stat(python)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", errors.New("agent project .venv Python executable is missing")
	}
	return python, nil
}
