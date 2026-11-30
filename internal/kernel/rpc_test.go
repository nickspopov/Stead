package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHostCapabilitiesSyncAsyncAndErrors(t *testing.T) {
	k := startKernel(t)
	calls := 0
	k.SetHandler(func(ctx context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		calls++
		if method == "fail" {
			return nil, errors.New("deliberately denied")
		}
		if method != "echo" {
			return nil, errors.New("unknown capability")
		}
		return arguments, nil
	})
	result := run(t, k, `import stead
first = stead.call('echo', n=40)
second = await stead.acall('echo', n=2)
first['n'] + second['n']`)
	if result.Error != "" || result.Value != "42" || calls != 2 {
		t.Fatalf("%+v calls=%d", result, calls)
	}
	result = run(t, k, "stead.call('fail')")
	if !strings.Contains(result.Error, "deliberately denied") {
		t.Fatalf("%+v", result)
	}
	result = run(t, k, "first['n']")
	if result.Value != "40" {
		t.Fatalf("host failure lost state: %+v", result)
	}
	k.SetHandler(nil)
	result = run(t, k, "stead.call('echo')")
	if !strings.Contains(result.Error, "not configured") {
		t.Fatalf("%+v", result)
	}
}

func TestHostCapabilityBoundsAndThreadRestriction(t *testing.T) {
	k := startKernel(t)
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"` + strings.Repeat("x", MaxHostBytes) + `"`), nil
	})
	result := run(t, k, "stead.call('big', text='x' * 300000)")
	if !strings.Contains(result.Error, "arguments exceed size bound") {
		t.Fatal(result.Error)
	}
	result = run(t, k, "stead.call('big')")
	if !strings.Contains(result.Error, "host result is invalid JSON or exceeds size bound") {
		t.Fatal(result.Error)
	}
	result = run(t, k, `import threading
errors = []
def other_thread():
    try:
        stead.call('big')
    except RuntimeError as e:
        errors.append(str(e))
t = threading.Thread(target=other_thread)
t.start()
t.join()
errors`)
	if result.Error != "" || !strings.Contains(result.Value, "active execution thread") {
		t.Fatalf("%+v", result)
	}
	if result := run(t, k, "42"); result.Value != "42" {
		t.Fatal(result)
	}
}

func TestHostCapabilityCancellationFencesPython(t *testing.T) {
	k := startKernel(t)
	started := make(chan struct{})
	handlerStopped := make(chan struct{})
	k.SetHandler(func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		close(handlerStopped)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	completed := make(chan error, 1)
	go func() { _, err := k.Execute(ctx, "stead.call('wait')"); completed <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("host call never started")
	}
	cancel()
	select {
	case err := <-completed:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation stuck in host handler")
	}
	select {
	case <-handlerStopped:
	case <-time.After(3 * time.Second):
		t.Fatal("handler context not canceled")
	}
	if _, err := k.Execute(context.Background(), "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestHostCapabilitiesRejectStaleTaskOrigin(t *testing.T) {
	k := startKernel(t)
	calls := 0
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		calls++
		return json.RawMessage("42"), nil
	})
	result := run(t, k, `import asyncio
gate = asyncio.Event()
async def from_old_cell():
    await gate.wait()
    try:
        stead.call('must_not_run')
    except RuntimeError as e:
        return str(e)
old_task = asyncio.create_task(from_old_cell())
await asyncio.sleep(0)`)
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	result = run(t, k, "gate.set()\nawait asyncio.sleep(0)\nawait old_task")
	if result.Error != "" || !strings.Contains(result.Value, "previous execution") || calls != 0 {
		t.Fatalf("%+v calls=%d", result, calls)
	}
	result = run(t, k, "await stead.acall('current_cell')")
	if result.Error != "" || result.Value != "42" || calls != 1 {
		t.Fatalf("%+v calls=%d", result, calls)
	}
}
