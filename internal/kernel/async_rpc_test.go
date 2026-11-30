package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func receiveCall(t *testing.T, calls <-chan string) string {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(3 * time.Second):
		t.Fatal("host callbacks did not overlap")
		return ""
	}
}

func TestConcurrentHostCallsAndSyncPump(t *testing.T) {
	k := startKernel(t)
	calls := make(chan string, 3)
	first, second := make(chan struct{}), make(chan struct{})
	k.SetHandler(func(ctx context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
		calls <- method
		var release <-chan struct{}
		switch method {
		case "first":
			release = first
		case "second":
			release = second
		case "ack":
			return arguments, nil
		default:
			return nil, errors.New("unexpected method")
		}
		select {
		case <-release:
			return json.Marshal(method)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := k.Execute(context.Background(), `import asyncio
left = asyncio.create_task(stead.acall('first'))
right = asyncio.create_task(stead.acall('second'))
finished, pending = await asyncio.wait([left, right], return_when=asyncio.FIRST_COMPLETED)
ack = stead.call('ack', completed=next(iter(finished)).result())
values = await asyncio.gather(left, right)
[ack, values]`)
		done <- outcome{result, err}
	}()
	a, b := receiveCall(t, calls), receiveCall(t, calls)
	if a == b || (a != "first" && a != "second") || (b != "first" && b != "second") {
		t.Fatalf("unexpected calls %q %q", a, b)
	}
	close(second)
	if ack := receiveCall(t, calls); ack != "ack" {
		t.Fatal(ack)
	}
	close(first)
	select {
	case got := <-done:
		if got.err != nil || got.result.Error != "" || got.result.Value != "[{'completed': 'second'}, ['first', 'second']]" {
			t.Fatalf("result=%+v err=%v", got.result, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("sync pump did not finish")
	}
	if result := run(t, k, "42"); result.Value != "42" {
		t.Fatal(result)
	}
}

func TestGatherOverlapsDelayedHostCallbacks(t *testing.T) {
	k := startKernel(t)
	started := make(chan string, 2)
	release := make(chan struct{})
	k.SetHandler(func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		started <- method
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if method == "denied" {
			return nil, errors.New("deliberate async failure")
		}
		return json.RawMessage("42"), nil
	})
	done := make(chan Result, 1)
	errs := make(chan error, 1)
	go func() {
		result, err := k.Execute(context.Background(), `import asyncio
ticks = 0
async def ticker():
    global ticks
    while True:
        ticks += 1
        await asyncio.sleep(0.001)
pulse = asyncio.create_task(ticker())
values = await asyncio.gather(stead.acall('ok'), stead.acall('denied'), return_exceptions=True)
pulse.cancel()
[values[0], str(values[1]), ticks > 1]`)
		if err != nil {
			errs <- err
			return
		}
		done <- result
	}()
	receiveCall(t, started)
	receiveCall(t, started)
	close(release)
	select {
	case result := <-done:
		if result.Error != "" || result.Value != "[42, 'deliberate async failure', True]" {
			t.Fatal(result)
		}
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("gather did not finish")
	}
}

func TestCanceledAsyncWaiterDrainsIssuedCall(t *testing.T) {
	k := startKernel(t)
	started := make(chan string, 1)
	release := make(chan struct{})
	var count atomic.Int32
	k.SetHandler(func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		count.Add(1)
		started <- method
		select {
		case <-release:
			return json.RawMessage("42"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() {
		result, err := k.Execute(context.Background(), `import asyncio
issued = asyncio.create_task(stead.acall('issued'))
await asyncio.sleep(0)
issued.cancel()
try:
    await issued
except asyncio.CancelledError:
    pass
42`)
		if err == nil && (result.Error != "" || result.Value != "42") {
			err = fmt.Errorf("%+v", result)
		}
		done <- err
	}()
	receiveCall(t, started)
	select {
	case err := <-done:
		t.Fatalf("returned without draining: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled waiter was not drained")
	}
	if result := run(t, k, "42"); result.Value != "42" || count.Load() != 1 {
		t.Fatal(result, count.Load())
	}
}

func TestCancellationStopsAllConcurrentCallbacks(t *testing.T) {
	k := startKernel(t)
	started, stopped := make(chan string, 2), make(chan string, 2)
	k.SetHandler(func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		started <- method
		<-ctx.Done()
		stopped <- method
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := k.Execute(ctx, "import asyncio\nawait asyncio.gather(stead.acall('one'), stead.acall('two'))")
		done <- err
	}()
	receiveCall(t, started)
	receiveCall(t, started)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation stuck")
	}
	receiveCall(t, stopped)
	receiveCall(t, stopped)
	if _, err := k.Execute(context.Background(), "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestStaleAsyncTaskCannotIssueHostCall(t *testing.T) {
	k := startKernel(t)
	var calls atomic.Int32
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage("42"), nil
	})
	result := run(t, k, `import asyncio
gate = asyncio.Event()
async def old_origin():
    await gate.wait()
    try:
        await stead.acall('forbidden')
    except RuntimeError as error:
        return str(error)
old = asyncio.create_task(old_origin())
await asyncio.sleep(0)`)
	if result.Error != "" {
		t.Fatal(result)
	}
	result = run(t, k, "gate.set()\nawait old")
	if result.Error != "" || !strings.Contains(result.Value, "previous execution") || calls.Load() != 0 {
		t.Fatal(result, calls.Load())
	}
}

func TestConcurrentHostCallCountAndByteBounds(t *testing.T) {
	k := startKernel(t)
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage("42"), nil
	})
	result := run(t, k, `import asyncio
values = await asyncio.gather(*(stead.acall('bounded') for _ in range(129)), return_exceptions=True)
[sum(value == 42 for value in values), str(values[-1])]`)
	if result.Error != "" || result.Value != "[128, 'too many outstanding host calls (maximum 128)']" {
		t.Fatal(result)
	}
	result = run(t, k, "await stead.acall('large', value='x' * 262144)")
	if !strings.Contains(result.Error, "arguments exceed size bound") {
		t.Fatal(result)
	}
	result = run(t, k, "await stead.acall('界' * 43)")
	if !strings.Contains(result.Error, "128 bytes") {
		t.Fatal(result)
	}
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"` + strings.Repeat("x", MaxHostBytes) + `"`), nil
	})
	result = run(t, k, "await stead.acall('large')")
	if !strings.Contains(result.Error, "host result is invalid JSON or exceeds size bound") {
		t.Fatal(result)
	}
}

func TestLargeConcurrentFramesAndMethodPayload(t *testing.T) {
	k := startKernel(t)
	k.SetHandler(func(_ context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
		return arguments, nil
	})
	result := run(t, k, `import asyncio
async def invoke(n):
    value = await stead.acall('echo', method='payload', index=n, text='x' * 200000)
    return [value['index'], len(value['text']), value['method']]
large = [asyncio.create_task(invoke(n)) for n in range(12)]
await asyncio.sleep(0)
sync = stead.call('echo', method='synchronous', text='y' * 200000)
values = await asyncio.gather(*large)
[values == [[n, 200000, 'payload'] for n in range(12)], sync['method']]`)
	if result.Error != "" || result.Value != "[True, 'synchronous']" {
		t.Fatal(result)
	}
}

func TestRealKernelRejectsOversizedFrameHeader(t *testing.T) {
	k := startKernel(t)
	_, err := k.Execute(context.Background(), fmt.Sprintf("import os, struct\nos.write(4, struct.pack('>I', %d))\nawait __import__('asyncio').sleep(10)", MaxFrameBytes+1))
	if err == nil || !strings.Contains(err.Error(), "frame length out of bounds") {
		t.Fatal(err)
	}
	if _, err := k.Execute(context.Background(), "42"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestHostResultByteBoundsUseUTF8(t *testing.T) {
	k := startKernel(t)
	for _, value := range []string{
		strings.Repeat("界", 50000),
		strings.Repeat("界", (MaxHostBytes-2)/3) + strings.Repeat("x", (MaxHostBytes-2)%3),
		strings.Repeat("😀", (MaxHostBytes-2)/4) + strings.Repeat("x", (MaxHostBytes-2)%4),
		strings.Repeat("x", MaxHostBytes-2),
	} {
		k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(value)
		})
		result := run(t, k, "len(await stead.acall('unicode'))")
		if result.Error != "" || result.Value != fmt.Sprint(len([]rune(value))) {
			t.Fatal(result)
		}
	}
}

func TestStartInDirectoryDoesNotChangeHostCWD(t *testing.T) {
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	k, err := StartInDirectory(context.Background(), pythonPath(t), script, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	result := run(t, k, "from pathlib import Path\nPath('worker-file').write_text('ok')\nPath.cwd().resolve() == Path("+fmt.Sprintf("%q", directory)+").resolve()")
	if result.Error != "" || result.Value != "True" {
		t.Fatal(result)
	}
	after, err := os.Getwd()
	if err != nil || after != before {
		t.Fatalf("host cwd changed: %q %q %v", before, after, err)
	}
	data, err := os.ReadFile(filepath.Join(directory, "worker-file"))
	if err != nil || string(data) != "ok" {
		t.Fatal(string(data), err)
	}
}

func TestStartInDirectoryRejectsRelativeOrMissingCWD(t *testing.T) {
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"relative", filepath.Join(t.TempDir(), "missing")} {
		k, err := StartInDirectory(context.Background(), pythonPath(t), script, directory)
		if err == nil {
			k.Close()
			t.Fatalf("accepted working directory %q", directory)
		}
	}
}

func TestHostUnicodeResultOverBoundIsRPCErrorNotKernelDeath(t *testing.T) {
	k := startKernel(t)
	payload, err := json.Marshal(strings.Repeat("界", (MaxHostBytes-2)/3) + "xxx")
	if err != nil || len(payload) <= MaxHostBytes {
		t.Fatal(len(payload), err)
	}
	k.SetHandler(func(context.Context, string, json.RawMessage) (json.RawMessage, error) { return payload, nil })
	result := run(t, k, "await stead.acall('over-bound')")
	if !strings.Contains(result.Error, "host result is invalid JSON or exceeds size bound") {
		t.Fatal(result)
	}
	if result := run(t, k, "42"); result.Error != "" || result.Value != "42" {
		t.Fatal(result)
	}
}
