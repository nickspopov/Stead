package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/skills"
)

func skillCLIHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"python":"fixture-python"}`), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := skills.New(skills.Config{AgentHome: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Scaffold("fixture-skill", "Temporary fixture", true); err != nil {
		t.Fatal(err)
	}
	return home
}
func skillFakeUV(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}
func skillFakeVenv(t *testing.T, home string) {
	t.Helper()
	env := filepath.Join(home, ".venv")
	if err := os.MkdirAll(filepath.Join(env, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env, "pyvenv.cfg"), []byte("include-system-site-packages = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env, "bin", "python"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
}
func skillCLICall(args []string, run skillUVRunner) (string, string, error) {
	var out, diag bytes.Buffer
	err := skillsCommandIO(context.Background(), args, &out, &diag, run)
	return out.String(), diag.String(), err
}
func TestSkillsCLIArgumentsAndNoImplicitInstall(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"install", "--help"}} {
		_, diag, err := skillCLICall(args, nil)
		if err != nil || !strings.Contains(diag, "stead skills install") {
			t.Fatalf("help %v %v %s", args, err, diag)
		}
	}
	for _, args := range [][]string{nil, {"list"}, {"install"}, {"install", "--home", "x"}, {"install", "--home", "x", "--name", "n", "extra"}} {
		if _, _, err := skillCLICall(args, nil); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	home := skillCLIHome(t)
	called := false
	run := func(context.Context, string, []string, string, []string) error { called = true; return nil }
	for _, name := range []string{"missing", "../fixture-skill"} {
		if _, _, err := skillCLICall([]string{"install", "--home", home, "--name", name}, run); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
	if called {
		t.Fatal("unvalidated skill ran installer")
	}
	if _, err := os.Stat(filepath.Join(home, ".venv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid selection created environment")
	}
}
func TestSkillsCLIExplicitInstallUsesSelectedSourceAndIsolatedEnvironment(t *testing.T) {
	home := skillCLIHome(t)
	skillFakeUV(t)
	secret := "synthetic-private-secret"
	for _, name := range []string{"API_KEY", "PYTHONPATH", "PYTHONHOME", "UV_INDEX_URL", "PIP_INDEX_URL", "VIRTUAL_ENV", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(name, secret)
	}
	var commands [][]string
	var scratch string
	run := func(ctx context.Context, executable string, args []string, dir string, env []string) error {
		if filepath.Base(executable) != "uv" {
			t.Fatal("wrong installer")
		}
		if !strings.Contains(dir, ".skill-install-") {
			t.Fatal("ambient install cwd")
		}
		scratch = dir
		joined := strings.Join(env, "\n")
		if strings.Contains(joined, secret) || !strings.Contains(joined, "HOME="+dir) || !strings.Contains(joined, "PYTHONNOUSERSITE=1") {
			t.Fatalf("unsafe environment %s", joined)
		}
		if !strings.Contains(strings.Join(args, " "), "--no-config --no-cache --no-python-downloads") {
			t.Fatalf("ambient uv configuration %v", args)
		}
		commands = append(commands, append([]string{}, args...))
		skillFakeVenv(t, home)
		return nil
	}
	out, diag, err := skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || !strings.Contains(strings.Join(commands[0], " "), "venv --python fixture-python") {
		t.Fatalf("missing explicit environment creation %v", commands)
	}
	joined := strings.Join(commands[1], " ")
	if !strings.Contains(joined, "--python "+filepath.Join(home, ".venv", "bin", "python")) || !strings.Contains(joined, "--editable "+filepath.Join(home, "skills", "fixture-skill")) || !strings.Contains(joined, "--no-sources") {
		t.Fatalf("wrong installation %s", joined)
	}
	if strings.Contains(out+diag, secret) || !strings.Contains(out, "existing kernels were not changed") {
		t.Fatalf("unsafe output %s %s", out, diag)
	}
	if _, err = os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("installer scratch HOME retained")
	}
	// A repeated explicit install reuses only this project's environment.
	commands = nil
	if _, _, err = skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run); err != nil || len(commands) != 1 {
		t.Fatalf("reinstall %v %v", err, commands)
	}
}
func TestSkillsCLIInstallRequiresIdleHomeAndHidesBuildErrors(t *testing.T) {
	home := skillCLIHome(t)
	skillFakeUV(t)
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	run := func(context.Context, string, []string, string, []string) error {
		called = true
		return errors.New("synthetic-secret-build-error")
	}
	if _, _, err = skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run); err == nil || !strings.Contains(err.Error(), "idle home") {
		t.Fatalf("running install %v", err)
	}
	if called {
		t.Fatal("installed beside active runtime")
	}
	owner.Close()
	out, diag, err := skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run)
	if err == nil || strings.Contains(out+diag+err.Error(), "synthetic-secret") {
		t.Fatalf("unsafe install failure %v %s %s", err, out, diag)
	}
	if _, err = os.Stat(filepath.Join(home, ".venv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed new environment was retained")
	}
	unlocked, err := service.Acquire(home)
	if err != nil {
		t.Fatalf("installer retained lock %v", err)
	}
	unlocked.Close()
}
func TestSkillsCLIHonorsConfiguredWinnerWithoutAmbientDiscovery(t *testing.T) {
	home := skillCLIHome(t)
	skillFakeUV(t)
	override := t.TempDir()
	overrideHome := filepath.Join(override, "configured")
	manager, err := skills.New(skills.Config{AgentHome: overrideHome})
	if err != nil {
		t.Fatal(err)
	}
	winner, err := manager.Scaffold("fixture-skill", "Configured winner", true)
	if err != nil {
		t.Fatal(err)
	}
	// Marshal with the same root config fields the runtime uses.
	content := `{"python":"fixture-python","skillPaths":["` + filepath.Join(overrideHome, "skills") + `"]}`
	if err = os.WriteFile(filepath.Join(home, "config.json"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var args []string
	run := func(_ context.Context, _ string, argv []string, _ string, _ []string) error {
		args = argv
		skillFakeVenv(t, home)
		return nil
	}
	if _, _, err = skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run); err != nil {
		t.Fatal(err)
	}
	if args[len(args)-1] != winner.Directory {
		t.Fatalf("wrong active source %v", args)
	}
}
func TestSkillPythonUsesOnlyCompleteIsolatedProjectVenv(t *testing.T) {
	home := t.TempDir()
	got, err := skillPython(home, "base-python")
	if err != nil || got != "base-python" {
		t.Fatalf("fallback %s %v", got, err)
	}
	target := t.TempDir()
	if err = os.Symlink(target, filepath.Join(home, ".venv")); err != nil {
		t.Fatal(err)
	}
	if _, err = skillPython(home, "base-python"); err == nil {
		t.Fatal("symlink environment accepted")
	}
	os.Remove(filepath.Join(home, ".venv"))
	skillFakeVenv(t, home)
	got, err = skillPython(home, "base-python")
	if err != nil || got != filepath.Join(home, ".venv", "bin", "python") {
		t.Fatalf("project interpreter %s %v", got, err)
	}
	if err = os.WriteFile(filepath.Join(home, ".venv", "pyvenv.cfg"), []byte("include-system-site-packages = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = skillPython(home, "base-python"); err == nil {
		t.Fatal("ambient system packages accepted")
	}
}

func TestSkillsCLIOwnerCanExplicitlyInstallModelDisabledSkill(t *testing.T) {
	home := skillCLIHome(t)
	skillFakeUV(t)
	manager, err := skills.New(skills.Config{AgentHome: home})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Update("fixture-skill", "---\nname: fixture-skill\ndescription: Owner-only fixture\ndisable-model-invocation: true\n---\n\n# Explicit owner skill\n")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := manager.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.PythonModules()) != 0 || len(catalog.OwnerPythonModules()) != 1 {
		t.Fatal("disabled skill not separated from automatic model imports")
	}
	commands := 0
	var selected string
	run := func(_ context.Context, _ string, args []string, _ string, _ []string) error {
		commands++
		selected = args[len(args)-1]
		skillFakeVenv(t, home)
		return nil
	}
	out, _, err := skillCLICall([]string{"install", "--home", home, "--name", "fixture-skill"}, run)
	if err != nil || commands != 2 || selected != filepath.Join(home, "skills", "fixture-skill") || !strings.Contains(out, "Installed configured skill") {
		t.Fatalf("explicit owner install blocked: commands=%d source=%s out=%s err=%v", commands, selected, out, err)
	}
	after, err := manager.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.PythonModules()) != 0 {
		t.Fatal("owner installation enabled automatic model import")
	}
}
