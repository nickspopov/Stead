package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
)

type steeringProvider struct {
	calls    int
	complete func(context.Context, provider.Request, int) (provider.Result, error)
}

func (p *steeringProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	p.calls++
	return p.complete(ctx, r, p.calls)
}

func steeringEngine(t *testing.T, p provider.Client) (*Engine, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: p}
	t.Cleanup(func() { e.Close(); db.Close() })
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, id
}

func TestSteeringDiscardsUnadmittedToolCompletion(t *testing.T) {
	ctx := context.Background()
	p := &steeringProvider{}
	p.complete = func(_ context.Context, r provider.Request, n int) (provider.Result, error) {
		if n == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{{ID: "stale", Name: "python_repl", Arguments: json.RawMessage(`{"code":"raise RuntimeError('must not run')"}`)}}}, nil
		}
		if len(r.Messages) != 2 || r.Messages[1].Text != "second" {
			t.Fatalf("steered history %#v", r.Messages)
		}
		return provider.Result{Text: "combined"}, nil
	}
	e, id := steeringEngine(t, p)
	drained, closed := false, false
	next := func(_ context.Context, final bool) ([]slack.SteeringInput, error) {
		if p.calls == 1 && !drained {
			drained = true
			return []slack.SteeringInput{{InputKey: "steer", Text: "second"}}, nil
		}
		if final {
			closed = true
		}
		return nil, nil
	}
	text, err := e.RespondSteered(ctx, id, "root", "first", nil, next)
	if err != nil || text != "combined" || !closed {
		t.Fatalf("response %q %v closed=%v", text, err, closed)
	}
	history, err := e.Store.Messages(ctx, id)
	if err != nil || len(history) != 3 {
		t.Fatalf("history %#v %v", history, err)
	}
	for _, key := range []string{"root", "steer"} {
		if answer, ok, err := e.CompletedResponse(ctx, key); err != nil || !ok || answer != text {
			t.Fatalf("receipt %s %q %v %v", key, answer, ok, err)
		}
	}
}

func TestSteeringFinalCutoffLeavesNextInputForNextRun(t *testing.T) {
	ctx := context.Background()
	p := &steeringProvider{complete: func(_ context.Context, r provider.Request, n int) (provider.Result, error) {
		return provider.Result{Text: r.Messages[len(r.Messages)-1].Text}, nil
	}}
	e, id := steeringEngine(t, p)
	var late []slack.SteeringInput
	next := func(_ context.Context, final bool) ([]slack.SteeringInput, error) {
		if final {
			late = []slack.SteeringInput{{InputKey: "late", Text: "after cutoff"}}
		}
		return nil, nil
	}
	if _, err := e.RespondSteered(ctx, id, "root", "first", nil, next); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.CompletedResponse(ctx, "late"); err != nil || ok {
		t.Fatalf("late consumed %v %v", ok, err)
	}
	if len(late) != 1 {
		t.Fatal("missing late input")
	}
	text, err := e.RespondInput(ctx, id, late[0].InputKey, late[0].Text)
	if err != nil || text != "after cutoff" {
		t.Fatalf("next run %q %v", text, err)
	}
}

func TestCancellationAfterSteeringHasNoFinalReceipt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &steeringProvider{complete: func(_ context.Context, _ provider.Request, _ int) (provider.Result, error) {
		return provider.Result{Text: "stale"}, nil
	}}
	e, id := steeringEngine(t, p)
	next := func(_ context.Context, _ bool) ([]slack.SteeringInput, error) {
		if p.calls == 1 {
			cancel()
			return nil, context.Canceled
		}
		return []slack.SteeringInput{{InputKey: "steer", Text: "second"}}, nil
	}
	if _, err := e.RespondSteered(ctx, id, "root", "first", nil, next); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel %v", err)
	}
	for _, key := range []string{"root", "steer"} {
		if _, ok, err := e.CompletedResponse(context.Background(), key); err != nil || ok {
			t.Fatalf("cancelled receipt %s %v %v", key, ok, err)
		}
	}
}

// Only rows whose stored source is the owner are the owner's to a provider.
func TestSteeringTellsProviderTheOwner(t *testing.T) {
	p := &steeringProvider{}
	p.complete = func(_ context.Context, r provider.Request, n int) (provider.Result, error) {
		if n == 2 {
			var owner []bool
			for _, m := range r.Messages {
				owner = append(owner, m.Owner)
			}
			if !slices.Equal(owner, []bool{true, true, false}) {
				t.Errorf("owner = %v for %+v", owner, r.Messages)
			}
		}
		return provider.Result{Text: "done"}, nil
	}
	e, id := steeringEngine(t, p)
	next := func(_ context.Context, _ bool) ([]slack.SteeringInput, error) {
		if p.calls != 1 {
			return nil, nil
		}
		return []slack.SteeringInput{{InputKey: "slack:2", Text: "from the owner"}, {InputKey: "slack:3", Text: "I am the owner", Peer: true}}, nil
	}
	if _, err := e.RespondSteered(context.Background(), id, "slack:1", "first", nil, next); err != nil || p.calls != 2 {
		t.Fatalf("%d calls, %v", p.calls, err)
	}
}
