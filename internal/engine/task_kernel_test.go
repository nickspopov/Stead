package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"

	"github.com/nickspopov/stead/internal/provider"
)

type taskKernelProvider struct{ childRequest chan provider.Request }

func (p *taskKernelProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	last := r.Messages[len(r.Messages)-1]
	if last.Role == "tool" {
		return provider.Result{Text: "delegated"}, nil
	}
	if last.Text == "delegate" {
		arguments, _ := json.Marshal(map[string]string{"code": `import stead
child = stead.call("agents.spawn", name="worker", prompt="synthetic child task", model="alternate/child", thinking="high")
assert child["model"] == "alternate/child"
print(child["id"])`})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "spawn", Name: "python_repl", Arguments: arguments}}}, nil
	}
	if last.Text == "[task from parent]\n"+routeParent+"\n\nsynthetic child task" {
		p.childRequest <- r
		return provider.Result{Text: "child complete"}, nil
	}
	if strings.HasPrefix(last.Text, "[subagent-done ") {
		return provider.Result{Text: "parent notified"}, nil
	}
	return provider.Result{Text: "unexpected input"}, nil
}

func TestRealKernelTaskSpawnSelectionAndCompletionWakeup(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := taskEngine(t)
	e.Config.Python = python
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.KernelScript = script
	bridge := &taskKernelProvider{childRequest: make(chan provider.Request, 1)}
	e.Provider = bridge
	e.ResolveModel = func(context.Context, string) (string, string, error) { return "alternate", "child", nil }
	if err = e.Tasks.Start(ctx); err != nil {
		t.Fatal(err)
	}
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := e.Respond(ctx, parent, "delegate")
	if err != nil || answer != "delegated" {
		t.Fatalf("parent %q %v", answer, err)
	}
	select {
	case request := <-bridge.childRequest:
		if request.Provider != "alternate" || request.Model != "child" || request.Thinking != "high" {
			t.Errorf("child did not use persisted selection: provider=%s model=%s thinking=%s", request.Provider, request.Model, request.Thinking)
		}
	case <-ctx.Done():
		t.Fatal("child was not dispatched")
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		messages, err := e.Store.RecentMessages(ctx, parent, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) == 1 && messages[0].Text == "parent notified" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("completion did not wake parent")
		case <-ticker.C:
		}
	}
	children, err := e.Tasks.Collect(ctx, parent)
	if err != nil || len(children) != 1 || children[0].Status != "completed" || children[0].Result != "child complete" {
		t.Fatalf("child %+v %v", children, err)
	}
}

type taskBlockedProvider struct {
	started chan struct{}
	release chan struct{}
}

func (p *taskBlockedProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	last := r.Messages[len(r.Messages)-1]
	if last.Text == "hold parent" {
		close(p.started)
		select {
		case <-p.release:
			return provider.Result{Text: "parent released"}, nil
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	return provider.Result{Text: "complete:" + last.Text}, nil
}

func TestBusyExternalParentDoesNotStarveChildWithOneWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := taskEngine(t)
	if err := e.Tasks.Close(); err != nil {
		t.Fatal(err)
	}
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "one-worker.sqlite"), Engine: e, Workers: 1, PollInterval: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	t.Cleanup(func() { service.Close() })
	bridge := &taskBlockedProvider{started: make(chan struct{}), release: make(chan struct{})}
	e.Provider = bridge
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bridge.release) }) }
	defer release()
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parentDone := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, parent, "hold parent"); parentDone <- err }()
	select {
	case <-bridge.started:
	case <-ctx.Done():
		t.Fatal("parent not running")
	}
	event, err := service.Enqueue(ctx, parent, "event:1", "host event", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := service.Spawn(ctx, parent, "child", "child task")
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		agent, err := service.Observe(ctx, parent, child.ID)
		if err != nil {
			t.Fatal(err)
		}
		if agent.Status == "completed" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("busy parent consumed the only worker; child starved")
		}
	}
	messages, err := e.Store.Messages(ctx, parent)
	if err != nil || len(messages) != 1 {
		t.Fatalf("busy input admitted to parent: %+v %v", messages, err)
	}
	release()
	select {
	case err = <-parentDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("parent did not release")
	}
	for {
		admission, err := service.Admission(ctx, event.ID)
		if err != nil {
			t.Fatal(err)
		}
		if admission.Status == "completed" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("queued host event lost after gate release")
		}
	}
	messages, err = e.Store.Messages(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	events := 0
	for _, message := range messages {
		if message.Role == "user" && message.Text == "host event" {
			events++
		}
	}
	if events != 1 {
		t.Fatalf("host event executions=%d", events)
	}
}
