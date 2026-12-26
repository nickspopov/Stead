package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type longCellProvider struct {
	code    string
	calls   int
	request chan weak.Pointer[provider.Message]
}

func (p *longCellProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.calls++
	if p.calls > 1 {
		return provider.Result{Text: "done"}, nil
	}
	p.request <- weak.Make(&r.Messages[0])
	arguments, err := json.Marshal(map[string]string{"code": p.code})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: arguments}}}, err
}

func TestRunningCellDoesNotHoldTheRequest(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	p := &longCellProvider{request: make(chan weak.Pointer[provider.Message], 1), code: fmt.Sprintf("import os, time\nopen(%q, 'w').close()\nwhile not os.path.exists(%q): time.sleep(0.01)", started, release)}
	e := &Engine{Store: db, Provider: p, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	defer e.Close()
	id, err := e.StartConversation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.Respond(ctx, id, strings.Repeat("x", 1<<16))
		done <- err
	}()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run ended before its cell started: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	collected := waitCollected(<-p.request)
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !collected {
		t.Fatal("the request is held while its cell runs")
	}
}
