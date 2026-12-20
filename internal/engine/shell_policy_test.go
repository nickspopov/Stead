package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/store"
)

func TestValidateShellEnv(t *testing.T) {
	if err := ValidateShellEnv(nil); err != nil {
		t.Fatalf("nil shellEnv rejected: %v", err)
	}
	if err := ValidateShellEnv(map[string]string{"npm_config_offline": "true", "PIP_NO_INDEX": "1", "EMPTY_VAL": ""}); err != nil {
		t.Fatalf("valid shellEnv rejected: %v", err)
	}
	for _, bad := range []map[string]string{
		{"": "1"},
		{"A=B": "1"},
		{"A B": "1"},
		{"A\tB": "1"},
		{"A\x00B": "1"},
		{"OK": "bad\x00val"},
	} {
		if err := ValidateShellEnv(bad); err == nil || !strings.Contains(err.Error(), "shellEnv") {
			t.Fatalf("shellEnv %v expected error, got: %v", bad, err)
		}
	}
}

func TestMergeShellEnvPrecedence(t *testing.T) {
	defaults := map[string]string{
		"npm_config_offline": "true",
		"PIP_NO_INDEX":       "1",
		"KEEP":               "default",
	}
	overrides := map[string]string{
		"npm_config_offline": "false",
		"PIP_NO_INDEX":       "",
		"EXTRA":              "caller",
	}
	got := mergeShellEnv(defaults, overrides)
	want := map[string]string{
		"npm_config_offline": "false",
		"PIP_NO_INDEX":       "",
		"KEEP":               "default",
		"EXTRA":              "caller",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeShellEnv=%v, want %v", got, want)
	}
	if defaults["npm_config_offline"] != "true" || overrides["KEEP"] != "" {
		t.Fatalf("mergeShellEnv mutated input maps: defaults=%v overrides=%v", defaults, overrides)
	}
	if got := mergeShellEnv(nil, overrides); !reflect.DeepEqual(got, overrides) {
		t.Fatalf("empty defaults mergeShellEnv=%v, want %v", got, overrides)
	}
	if got := mergeShellEnv(defaults, nil); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("nil overrides mergeShellEnv=%v, want %v", got, defaults)
	}
}

func TestKernelEnvironmentPrecedence(t *testing.T) {
	cfg := Config{
		KernelEnv: []string{"STEAD_HOME=/host/home", "STEAD_ROOT=/host/root"},
		ShellEnv: map[string]string{
			"PIP_NO_INDEX":       "1",
			"npm_config_offline": "true",
			"STEAD_HOME":         "/shadow",
		},
	}
	got := kernelEnvironment(cfg)
	want := []string{
		"PIP_NO_INDEX=1",
		"STEAD_HOME=/shadow",
		"npm_config_offline=true",
		"STEAD_HOME=/host/home",
		"STEAD_ROOT=/host/root",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kernelEnvironment=%v, want %v", got, want)
	}
	if got := kernelEnvironment(Config{KernelEnv: cfg.KernelEnv}); !reflect.DeepEqual(got, cfg.KernelEnv) {
		t.Fatalf("empty ShellEnv kernelEnvironment=%v, want %v", got, cfg.KernelEnv)
	}
}

func TestBoardDataManagerReceivesShellEnv(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := &Engine{
		Store: db,
		Config: Config{
			BoardHome: "/tmp/board-home",
			KernelEnv: []string{"STEAD_ROOT=/tmp/root"},
			ShellEnv:  map[string]string{"npm_config_offline": "true", "PIP_NO_INDEX": "1"},
		},
	}
	defer e.Close()
	got := e.boardManager().Env
	want := []string{"PIP_NO_INDEX=1", "npm_config_offline=true", "STEAD_ROOT=/tmp/root", "STEAD_HOME=/tmp/board-home"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("boardManager.Env=%v, want %v", got, want)
	}
}

func TestShellStartEnvPolicyAndOverride(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	e := &Engine{
		Store:     db,
		Processes: shells,
		Config: Config{
			Provider: "test",
			Model:    "fast",
			ShellEnv: map[string]string{
				"npm_config_offline": "true",
				"PIP_NO_INDEX":       "1",
			},
		},
	}
	t.Cleanup(func() { shells.Close(); e.Close(); db.Close() })
	owner, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}

	runAndRead := func(args string) string {
		t.Helper()
		raw, err := e.processCapability(ctx, owner, "shell.start", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var h processes.Handle
		if err := json.Unmarshal(raw, &h); err != nil {
			t.Fatal(err)
		}
		waited, err := e.Processes.Await(ctx, owner, h.ID, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if waited.Running || waited.ExitCode == nil || *waited.ExitCode != 0 {
			t.Fatalf("unexpected shell result: %+v", waited)
		}
		out, err := e.Processes.Output(ctx, owner, h.ID)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.Stdout)
	}

	got := runAndRead(`{"command":"printf '%s|%s' \"$(printenv npm_config_offline)\" \"$(printenv PIP_NO_INDEX)\""}`)
	if got != "true|1" {
		t.Fatalf("shellEnv output = %q, want %q", got, "true|1")
	}

	got = runAndRead(`{"command":"printf '%s|%s' \"$(printenv npm_config_offline)\" \"$(printenv PIP_NO_INDEX)\"","env":{"npm_config_offline":"false"}}`)
	if got != "false|1" {
		t.Fatalf("overridden shellEnv output = %q, want %q", got, "false|1")
	}
}

func TestKernelAndBashReceiveShellEnv(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	e := &Engine{
		Store:     db,
		Processes: shells,
		Config: Config{
			Python:       python,
			KernelScript: script,
			Provider:     "test",
			Model:        "fast",
			KernelEnv:    []string{"STEAD_HOME=/expected/home"},
			ShellEnv: map[string]string{
				"npm_config_offline": "true",
				"PIP_NO_INDEX":       "1",
				"STEAD_HOME":         "/must-not-win",
			},
		},
	}
	t.Cleanup(func() { shells.Close(); e.Close(); db.Close() })

	owner, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := e.get(owner)
	if err := e.ensureKernel(ctx, owner, s, e.Config); err != nil {
		t.Fatal(err)
	}
	s.kernel.SetHandler(func(hctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return e.processCapability(hctx, owner, method, raw)
	})

	result, err := s.kernel.Execute(ctx, `
import os, subprocess
assert os.environ.get("npm_config_offline") == "true", os.environ.get("npm_config_offline")
assert os.environ.get("PIP_NO_INDEX") == "1", os.environ.get("PIP_NO_INDEX")
assert os.environ.get("STEAD_HOME") == "/expected/home", os.environ.get("STEAD_HOME")
sub = subprocess.check_output(["printenv", "npm_config_offline"], text=True).strip()
assert sub == "true", sub
r1 = await bash("printenv npm_config_offline")
assert r1.exit_code == 0 and r1.output.strip() == "true", r1
r2 = await bash("printenv npm_config_offline", env={"npm_config_offline": "false"})
assert r2.exit_code == 0 and r2.output.strip() == "false", r2
r3 = await bash("printenv PIP_NO_INDEX", env={"npm_config_offline": "false"})
assert r3.exit_code == 0 and r3.output.strip() == "1", r3
print("kernel-and-bash-shell-env-ok")
`)
	if err != nil || result.Error != "" || strings.TrimSpace(result.Stdout) != "kernel-and-bash-shell-env-ok" {
		t.Fatalf("kernel execution failed: err=%v result=%+v", err, result)
	}
}
