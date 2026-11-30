package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

// The pinned bridge validates selections from its catalog without credentials.
func modelOperatorHome(t *testing.T) (string, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable; pinned catalog validation requires existing Node")
	}
	repository, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(repository, "provider", "node_modules", "@earendil-works", "pi-ai", "package.json")); err != nil {
		t.Skip("existing pinned provider dependencies unavailable")
	}
	home := t.TempDir()
	data, err := json.Marshal(map[string]any{"provider": "kimi-coding", "model": "k3", "thinking": "high", "node": node, "python": "/missing/python", "repository": repository, "maxKernels": 3})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return home, id
}

func modelOperatorCall(t *testing.T, args ...string) (modelSelection, error) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	err := modelCommandIO(context.Background(), append(args, "--json"), &out, &diagnostic)
	var selected modelSelection
	if err == nil {
		if decodeErr := json.Unmarshal(out.Bytes(), &selected); decodeErr != nil {
			t.Fatalf("output %q: %v", out.String(), decodeErr)
		}
	}
	return selected, err
}

func TestModelCommandDefaultShowSet(t *testing.T) {
	home, _ := modelOperatorHome(t)
	selected, err := modelOperatorCall(t, "show", "--home", home)
	if err != nil || selected != (modelSelection{"default", "kimi-coding", "k3", "high", "next runtime start"}) {
		t.Fatalf("show %+v %v", selected, err)
	}
	if _, err = modelOperatorCall(t, "set", "--home", home, "anthropic/claude-sonnet-4-6"); err != nil {
		t.Fatal(err)
	}
	if selected, err = modelOperatorCall(t, "set", "--home", home, "kimi-coding/k3", "--thinking", "max"); err != nil || selected.Thinking != "max" {
		t.Fatalf("set %+v %v", selected, err)
	}
	for _, args := range [][]string{
		{"set", "--home", home, "kimi-coding/missing"},
		{"set", "--home", home, "kimi-coding/k3", "--thinking", "xhigh"},
		{"set", "--home", home},
		{"show", "--home", home, "kimi-coding/k3"},
	} {
		if _, err = modelOperatorCall(t, args...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["provider"] != "kimi-coding" || saved["model"] != "k3" || saved["thinking"] != "max" || saved["maxKernels"] != float64(3) || saved["python"] != "/missing/python" {
		t.Fatalf("config %s", data)
	}
	if info, err := os.Stat(filepath.Join(home, "config.json")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config mode %v %v", info, err)
	}
	if _, err = modelOperatorCall(t, "set", "--home", home, "anthropic/claude-sonnet-4-6", "--thinking", ""); err != nil {
		t.Fatal(err)
	}
	if data, err = os.ReadFile(filepath.Join(home, "config.json")); err != nil || strings.Contains(string(data), "thinking") {
		t.Fatalf("cleared thinking kept: %s %v", data, err)
	}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err = modelOperatorCall(t, "set", "--home", home, "kimi-coding/k3"); err == nil || !strings.Contains(err.Error(), "idle home") {
		t.Fatalf("running home accepted default change: %v", err)
	}
	if selected, err = modelOperatorCall(t, "show", "--home", home); err != nil || selected.Provider != "anthropic" {
		t.Fatalf("default show on running home: %+v %v", selected, err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(home, ".config-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary config left behind: %v %v", leftovers, err)
	}
}

func TestModelCommandConversationShowSet(t *testing.T) {
	home, id := modelOperatorHome(t)
	selected, err := modelOperatorCall(t, "show", "--home", home, "--conversation", id)
	if err != nil || selected != (modelSelection{"conversation", "kimi-coding", "k3", "high", "next run"}) {
		t.Fatalf("show %+v %v", selected, err)
	}
	selected, err = modelOperatorCall(t, "set", "--home", home, "--conversation", id, "anthropic/claude-sonnet-4-6", "--thinking", "max")
	if err != nil || selected != (modelSelection{"conversation", "anthropic", "claude-sonnet-4-6", "max", "next run"}) {
		t.Fatalf("set %+v %v", selected, err)
	}
	if _, err = modelOperatorCall(t, "set", "--home", home, "--conversation", "missing", "kimi-coding/k3"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown conversation: %v", err)
	}
	if selected, err = modelOperatorCall(t, "show", "--home", home); err != nil || selected.Model != "k3" {
		t.Fatalf("conversation switch changed default: %+v %v", selected, err)
	}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err = modelOperatorCall(t, "set", "--home", home, "--conversation", id, "kimi-coding/k3"); err == nil || !strings.Contains(err.Error(), "idle home") {
		t.Fatalf("running home accepted: %v", err)
	}
}
