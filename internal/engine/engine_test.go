package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type scripted struct {
	calls int
	t     *testing.T
}

func (p *scripted) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	p.calls++
	if p.calls == 1 {
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell1", Name: "python_repl", Arguments: json.RawMessage(`{"code":"answer = 40 + 2; print(answer)"}`)}}}, nil
	}
	if len(r.Messages) < 4 || r.Messages[len(r.Messages)-1].Role != "tool" {
		p.t.Fatalf("missing persisted tool history: %#v", r.Messages)
	}
	return provider.Result{Text: "42"}, nil
}
func TestRealKernelConversationSurvivesStoreReopen(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	dbpath := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	p := &scripted{t: t}
	e := &Engine{Store: db, Provider: p, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	answer, err := e.Respond(context.Background(), id, "compute")
	if err != nil {
		t.Fatal(err)
	}
	if answer != "42" {
		t.Fatal(answer)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	messages, err := db.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 5 || messages[4].Text != "42" {
		t.Fatalf("lost history: %#v", messages)
	}
}
