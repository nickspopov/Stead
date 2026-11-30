package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// cellProvider answers a user turn with one python_repl cell and the cell
// result with a final text.
type cellProvider struct{ calls atomic.Int64 }

func (p *cellProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	n := p.calls.Add(1)
	if r.Messages[len(r.Messages)-1].Role == "tool" {
		return provider.Result{Text: "done: 42"}, nil
	}
	args, _ := json.Marshal(map[string]string{"code": "value = 6 * 7\nprint(value)"})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: fmt.Sprintf("cell-%d", n), Name: "python_repl", Arguments: args}}}, nil
}

// startDaemon composes a real engine, scheduler, process service, memory and
// host in a temporary home and serves the local API on the owner socket,
// like stead daemon does.
func startDaemon(t *testing.T) string {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithCancel(context.Background())
	home := t.TempDir()
	var closers []func()
	t.Cleanup(func() {
		cancel()
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	must(err)
	closers = append(closers, func() { db.Close() })
	mem, err := memory.Open(filepath.Join(home, "memory"))
	must(err)
	must(mem.Init(ctx))
	script, err := filepath.Abs("../../python/stead_repl.py")
	must(err)
	runtime := &engine.Engine{Store: db, Memory: mem, Provider: &cellProvider{},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Config:        engine.Config{Python: python, KernelScript: script, Provider: "test", Model: "fake", Thinking: "low"}}
	hub := engine.NewHub()
	runtime.Observer = hub
	closers = append(closers, func() { runtime.Close() })
	must(runtime.ConfigureSessions())
	h := &host.Host{Home: home, Engine: runtime, Store: db, Memory: mem}
	closers = append(closers, func() { h.Close() })
	scheduler, err := tasks.Open(tasks.Config{Path: filepath.Join(home, "tasks.sqlite"), Workers: 2, Engine: runtime, PollInterval: 10 * time.Millisecond,
		ResolveDestination: h.ResolveDestination, Deliver: h.Deliver, RootPeers: runtime.RootSessionPeers, ListRootPeers: runtime.ListRootSessionPeers, DeleteConversation: runtime.DeleteAgentConversation})
	must(err)
	runtime.Tasks, h.Tasks = scheduler, scheduler
	closers = append(closers, func() { scheduler.Close() })
	procs, err := processes.Open(processes.Config{Root: filepath.Join(home, "processes"), Notify: runtime.NotifyProcess})
	must(err)
	runtime.Processes, h.Processes = procs, procs
	closers = append(closers, func() { procs.Close() })
	api, err := apiserver.NewHandler(apiserver.Config{Host: h, Hub: hub, Instance: "tui1", State: func() string { return "running" }})
	must(err)
	owner, err := service.Acquire(home)
	must(err)
	closers = append(closers, func() { owner.Close() })
	must(owner.StartControl(ctx, service.Controls{API: api, ConnContext: localapi.ConnContext}))
	must(scheduler.Start(ctx))
	closers = append(closers, func() { scheduler.Stop(context.Background()) })
	return home
}

// pump feeds real subscription updates into m until done holds.
func pump(t *testing.T, m *Model, updates <-chan localclient.Update, what string, done func() bool) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for !done() {
		select {
		case u := <-updates:
			deliver(m, u)
		case <-time.After(200 * time.Millisecond):
			drive(m, m.fetch(keySnapshot))
		case <-deadline:
			t.Fatalf("timeout waiting for %s:\n%s", what, screen(m))
		}
	}
}

func TestTUIAgainstRealDaemon(t *testing.T) {
	home := startDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := localclient.New(home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	m := New(ctx, client.Profile(localapi.DefaultProfile), home)
	m.width, m.height = 100, 30
	updates := client.Subscribe(ctx, "")
	pump(t, m, updates, "connection", func() bool { return m.conn == labelConnected && m.info != nil })

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	press(m, "n")
	typeText(m, "inbox 👋", false)
	press(m, "enter")
	typeText(m, dir, true)
	press(m, "enter", "enter") // working directory, home default model
	if m.open == "" || m.focus != paneComposer || m.snap == nil || m.snap.Conversation.CWD != dir {
		t.Fatalf("open=%q focus=%v status=%q snapshot=%+v", m.open, m.focus, m.status, m.snap)
	}
	typeText(m, "compute 6×7", true)
	press(m, "enter")
	pump(t, m, updates, "answer", func() bool {
		rows := m.rows()
		return len(rows) > 0 && rows[len(rows)-1].Kind == localapi.RowAssistant && !m.snap.Conversation.Active
	})
	rows := m.rows()
	if len(rows) != 3 || rows[0].Text.Text != "compute 6×7" || rows[1].Step == nil || rows[1].Step.Stdout == nil || strings.TrimSpace(rows[1].Step.Stdout.Text) != "42" {
		t.Fatalf("rows = %+v", rows)
	}
	if len(m.pending) != 0 {
		t.Fatalf("pending not settled: %+v", m.pending)
	}
	press(m, "esc", "k", "enter")
	view := screen(m)
	for _, want := range []string{"done: 42", "value = 6 * 7", "output:", "inbox 👋"} {
		if !strings.Contains(view, want) {
			t.Fatalf("screen lacks %q:\n%s", want, view)
		}
	}
	press(m, "x")
	if m.confirmStop || !strings.Contains(m.status, "Nothing is running") {
		t.Fatalf("stop offered for an idle conversation: %q", m.status)
	}
	press(m, "5")
	if m.timings == nil || len(m.timings.Runs) != 1 || m.timings.Runs[0].ToolCalls != 1 {
		t.Fatalf("timings = %+v", m.timings)
	}
	press(m, "4")
	if m.mem.revision == "" || m.mem.listing == nil {
		t.Fatalf("memory = %+v status=%q", m.mem, m.status)
	}
}
