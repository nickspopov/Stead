package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
)

type childCWDProvider struct{ cwd string }

func (p *childCWDProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	if r.Messages[len(r.Messages)-1].Role != "tool" {
		args, _ := json.Marshal(map[string]string{"code": "import os; print(os.getcwd())"})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cwd", Name: "python_repl", Arguments: args}}}, nil
	}
	var output struct {
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil {
		return provider.Result{}, err
	}
	p.cwd = output.Stdout
	return provider.Result{Text: "done"}, nil
}

func TestManagedParentCWDInheritedByChildKernelAndRestart(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	e := taskEngine(t)
	e.Config.Python = python
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.KernelScript = script
	if err = e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	parent, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "parent", CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	cwd = parent.CWD
	child, err := e.Tasks.Spawn(ctx, parent.ID, "child", "report cwd")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := e.Tasks.Spawn(ctx, child.ID, "nested", "report cwd")
	if err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Config: e.Config}
	config, err := restarted.modelConfig(ctx, nested.ID)
	if err != nil || config.WorkingDirectory != cwd {
		t.Fatalf("persisted child cwd %+v %v", config, err)
	}
	provider := &childCWDProvider{}
	e.Provider = provider
	if _, err = e.Respond(ctx, child.ID, "report cwd"); err != nil {
		t.Fatal(err)
	}
	if provider.cwd != cwd+"\n" {
		t.Fatalf("child kernel cwd %q want %q", provider.cwd, cwd)
	}
}
