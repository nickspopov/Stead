package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestChildScheduledJobHasNoTransportDestination(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, root, "worker", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	spec := json.RawMessage(`{"name":"check","prompt":"synthetic","at":"2099-01-01T00:00:00Z"}`)
	for conversation, want := range map[string]string{root: root, child.ID: ""} {
		if _, err = e.taskCapability(ctx, conversation, "jobs.schedule", spec); err != nil {
			t.Fatal(err)
		}
		jobs, err := e.Tasks.AgentJobs(ctx, conversation)
		if err != nil || len(jobs) != 1 || jobs[0].Destination != want {
			t.Fatalf("%s jobs %+v %v", conversation, jobs, err)
		}
	}
}

func TestJobScheduledByALocallyAnsweredRunStaysLocal(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spec := json.RawMessage(`{"name":"check","prompt":"synthetic","at":"2099-01-01T00:00:00Z"}`)
	if _, err = e.taskCapability(tasks.WithRunDestination(ctx, root, ""), root, "jobs.schedule", spec); err != nil {
		t.Fatal(err)
	}
	jobs, err := e.Tasks.AgentJobs(ctx, root)
	if err != nil || len(jobs) != 1 || jobs[0].Destination != "" {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
}

type failingProvider struct{}

func (failingProvider) Complete(context.Context, provider.Request) (provider.Result, error) {
	return provider.Result{}, errors.New("provider down")
}

// A shell started by a locally answered run wakes the conversation with a
// [bash-done] turn whose failure stays local; one started outside such a run
// (a Slack turn) still delivers its failure note.
func TestBashDoneFollowsTheStartingRunDestination(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: failingProvider{}, Config: Config{Provider: "test", Model: "fast"}}
	var mu sync.Mutex
	var delivered []tasks.Delivery
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, PollInterval: 5 * time.Millisecond,
		ResolveDestination: func(_ context.Context, conv string) (string, error) { return conv, nil },
		Deliver: func(_ context.Context, d tasks.Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			delivered = append(delivered, d)
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	shells, err := processes.Open(processes.Config{Root: t.TempDir(), Notify: e.NotifyProcess})
	if err != nil {
		t.Fatal(err)
	}
	e.Processes = shells
	t.Cleanup(func() { shells.Close(); service.Close(); e.Close(); db.Close() })
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	owner, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	finished := func(runCtx context.Context) tasks.Admission {
		t.Helper()
		raw, err := e.processCapability(runCtx, owner, "shell.start", json.RawMessage(`{"command":"true"}`))
		if err != nil {
			t.Fatal(err)
		}
		var h processes.Handle
		if err = json.Unmarshal(raw, &h); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if a, ok, err := service.AdmissionByKey(ctx, owner, h.ID+":completed"); err != nil {
				t.Fatal(err)
			} else if ok && a.Status == "failed" {
				return a
			}
			if time.Now().After(deadline) {
				t.Fatal("bash-done turn did not fail")
			}
		}
	}
	finished(tasks.WithRunDestination(ctx, owner, ""))
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	n := len(delivered)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("failure of a locally started shell delivered: %+v", delivered)
	}
	slack := finished(ctx)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		n, got := len(delivered), delivered
		mu.Unlock()
		if n == 1 && got[0].ID == slack.ID && got[0].Destination == owner {
			break
		}
		if n > 1 || time.Now().After(deadline) {
			t.Fatalf("Slack-started shell failure deliveries %+v", got)
		}
	}
}
