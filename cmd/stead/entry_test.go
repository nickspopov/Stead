package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/processes"
)

// TestMain points the default home at a missing temp path: a command run
// without --home must never reach the owner's live home. The test binary is
// also the shell monitor of daemon tests.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "process-monitor" {
		if err := processes.RunMonitor(context.Background(), os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 4 && os.Args[1] == "agy-mcp" {
		if err := runAgyMCP(os.Args[2:]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "stead-cmd-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("STEAD_HOME", filepath.Join(dir, "no-home"))
	os.Setenv("STEAD_ROOT", filepath.Join(dir, "no-root"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestStatusUninitializedHome(t *testing.T) {
	var out bytes.Buffer
	if err := statusCommand(nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Home: " + os.Getenv("STEAD_HOME"), "Service: never started", "Daemon API: not reachable", "Config: missing"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestStrayArgumentsNeverFallBackToTheDefaultHome(t *testing.T) {
	explicit := filepath.Join(t.TempDir(), "explicit")
	saved := os.Args
	defer func() { os.Args = saved }()
	for _, command := range []string{"init", "stop", "restart", "chat"} {
		os.Args = []string{"stead", command, "stray", "--home", explicit}
		if err := run(); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
			t.Fatalf("%s: %v", command, err)
		}
	}
	for _, path := range []string{explicit, os.Getenv("STEAD_HOME")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s touched: %v", path, err)
		}
	}
}

func TestModelRejectsExplicitlyEmptyConversation(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"provider":"a","model":"b"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, args := range [][]string{{"set", "x/y", "--conversation", "", "--home", home}, {"--conversation", " ", "--home", home}} {
		if err := modelCommandIO(context.Background(), args, &out, &out); err == nil || !strings.Contains(err.Error(), "--conversation is empty") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(home, "config.json")); string(data) != `{"provider":"a","model":"b"}` {
		t.Fatalf("config changed: %s", data)
	}
}
