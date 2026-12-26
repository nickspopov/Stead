package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type gcStepProvider struct {
	calls      int
	stepMsg    weak.Pointer[provider.Message]
	nativeRec  func(provider.Message) error
	withPython bool
}

func (p *gcStepProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	p.calls++
	if p.calls == 1 {
		if len(r.Messages) > 0 {
			p.stepMsg = weak.Make(&r.Messages[0])
		}
		if r.Native != nil {
			p.nativeRec = r.Native.Record
		}
		if p.withPython {
			return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell1", Name: "python_repl", Arguments: json.RawMessage(`{"code":"x = 1"}`)}}}, nil
		}
	}
	return provider.Result{Text: "done"}, nil
}

func waitCollected[T any](p weak.Pointer[T]) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if p.Value() == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return p.Value() == nil
}

type gcSentinel struct {
	pad [64]byte
	ref *byte
}

func runSteeredWithSentinel(t *testing.T, e *Engine, id string) weak.Pointer[gcSentinel] {
	t.Helper()
	sentinel := &gcSentinel{ref: new(byte)}
	sentinel.pad[0] = 7
	w := weak.Make(sentinel)
	next := func(ctx context.Context, run string, final bool) (bool, error) {
		_ = sentinel.pad[0]
		_ = sentinel.ref
		return false, nil
	}
	payload := strings.Repeat("x", 1<<16)
	answer, err := e.respondSteered(context.Background(), id, payload, nil, nil, "", next)
	if err != nil {
		t.Fatal(err)
	}
	if answer != "done" {
		t.Fatalf("unexpected answer: %q", answer)
	}
	return w
}

func TestToolHandlerReleasesTurnAndStepState(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	p := &gcStepProvider{withPython: true}
	e := &Engine{Store: db, Provider: p, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	defer e.Close()
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wNext := runSteeredWithSentinel(t, e, id)
	if e.get(id).kernel == nil {
		t.Fatal("expected kernel to stay alive after run")
	}
	if !waitCollected(p.stepMsg) {
		t.Fatal("step messages retained while idle kernel stays alive")
	}
	if !waitCollected(wNext) {
		t.Fatal("turn state retained while idle kernel stays alive")
	}
	if e.get(id).kernel == nil {
		t.Fatal("kernel closed unexpectedly during GC check")
	}
}

func TestNativeRecordReleasesTurn(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := &gcStepProvider{}
	e := &Engine{Store: db, Provider: p, Config: Config{Provider: "test", Model: "test", NativeTools: []string{"web_search"}}}
	defer e.Close()
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wNext := runSteeredWithSentinel(t, e, id)
	if p.nativeRec == nil {
		t.Fatal("expected native Record closure")
	}
	if !waitCollected(wNext) {
		t.Fatal("turn state retained by req.Native.Record closure")
	}
	runtime.KeepAlive(p.nativeRec)
}
