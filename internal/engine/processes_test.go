package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nickspopov/stead/internal/provider"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/processes"
)

func TestShellJSONBudgetMeasuresEscaping(t *testing.T) {
	for _, text := range []string{strings.Repeat("a", 150000), strings.Repeat("\x00\n\"\\<>", 100000), strings.Repeat(string([]byte{0xff}), 500000)} {
		raw, err := boundedShellOutput(processes.Output{Stdout: text, Stderr: text, Combined: text})
		if err != nil || len(raw) > shellResultBudget || !json.Valid(raw) {
			t.Fatalf("output size %d err %v", len(raw), err)
		}
		var output processes.Output
		if err = json.Unmarshal(raw, &output); err != nil || !output.Truncated {
			t.Fatal(output, err)
		}
		raw, err = boundedShellTail(text, false)
		if err != nil || len(raw) > shellResultBudget || !json.Valid(raw) {
			t.Fatalf("tail size %d err %v", len(raw), err)
		}
		var tail shellTailResult
		if err = json.Unmarshal(raw, &tail); err != nil {
			t.Fatal(err)
		}
		if len(text) > shellResultBudget && !tail.Truncated {
			t.Fatal("tail did not expose truncation")
		}
	}
}

func TestShellLargeOutputAndTailCrossRealHostRPC(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	k, err := kernel.Start(ctx, python, script)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	output := processes.Output{Stdout: strings.Repeat("a", 150000), Combined: strings.Repeat("a", 150000)}
	// Exercise the actual kernel frame checks and Python decoding, not only the
	// marshal helper. NUL output then checks sixfold JSON escape expansion.
	k.SetHandler(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == "shell.output" {
			return boundedShellOutput(output)
		}
		return boundedShellTail(strings.Repeat("\x00", 500000), false)
	})
	result, err := k.Execute(ctx, `import stead
out = await stead.acall("shell.output", id="fixture")
assert out["truncated"] and 0 < len(out["combined"]) < 150000
tail = await stead.acall("shell.tail", id="fixture")
assert tail["truncated"] and len(tail["output"]) > 0
print("bounded-rpc-ok")`)
	if err != nil || result.Error != "" || result.Stdout != "bounded-rpc-ok\n" {
		t.Fatal(result, err)
	}
	output = processes.Output{Stdout: strings.Repeat("\x00", 500000), Combined: strings.Repeat("\x00", 500000)}
	result, err = k.Execute(ctx, `out = await stead.acall("shell.output", id="fixture")
assert out["truncated"] and len(out["combined"]) > 0
print("escaped-rpc-ok")`)
	if err != nil || result.Error != "" || result.Stdout != "escaped-rpc-ok\n" {
		t.Fatal(result, err)
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "process-monitor" {
		if err := processes.RunMonitor(context.Background(), os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestActualBashLargeOutputAwaitAcrossKernelAndMonitor(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	e := taskEngine(t)
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer shells.Close()
	e.Processes = shells
	owner, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	k, err := kernel.Start(ctx, python, script)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	k.SetHandler(func(ctx context.Context, method string, args json.RawMessage) (json.RawMessage, error) {
		return e.processCapability(ctx, owner, method, args)
	})
	result, err := k.Execute(ctx, `h = bash("head -c 150000 /dev/zero | tr '\\0' 'a'")
r = await h
assert not r.running and r.exit_code == 0 and r.truncated
assert 0 < len(r.output) < 150000
assert (await h).exit_code == 0
h = bash("head -c 300000 /dev/zero")
r = await h
assert not r.running and r.exit_code == 0 and r.truncated
assert len(r.output) > 0
tail = h.tail(1)
assert len(tail) > 0 and h.tail_truncated
print("actual-shell-rpc-ok")`)
	if err != nil || result.Error != "" || result.Stdout != "actual-shell-rpc-ok\n" {
		t.Fatal(result, err)
	}
}

type shellCompletionProvider struct {
	mu          sync.Mutex
	observation string
	gateFile    string
	expectTool  string
	completions int
	answers     int
	wake        chan struct{}
	deferred    chan error
}

func (p *shellCompletionProvider) Complete(ctx context.Context, request provider.Request) (provider.Result, error) {
	last := request.Messages[len(request.Messages)-1]
	if last.Role == "tool" {
		if p.expectTool != "" && !strings.Contains(last.Text, p.expectTool) {
			return provider.Result{}, fmt.Errorf("tool output missing %q: %s", p.expectTool, last.Text)
		}
		if p.observation == "background" {
			// Keep the foreground turn busy until the real notification callback
			// has deferred completion, regardless of monitor startup/retry timing.
			select {
			case err := <-p.deferred:
				if err == nil || err.Error() != "process completion deferred until foreground turn ends" {
					return provider.Result{}, fmt.Errorf("expected busy-turn deferred callback, got %v", err)
				}
			case <-ctx.Done():
				return provider.Result{}, ctx.Err()
			}
		}
		return provider.Result{Text: "shell turn complete"}, nil
	}
	if strings.HasPrefix(last.Text, "[bash-done]") {
		p.mu.Lock()
		p.completions++
		p.mu.Unlock()
		select {
		case p.wake <- struct{}{}:
		default:
		}
		return provider.Result{Text: "background completion received"}, nil
	}
	waitTerminal := `h = bash("printf observed")
while True:
    receipt = next(r for r in await __import__('stead').acall("shell.list") if r["id"] == h.id)
    if not receipt["running"]:
        break
    await __import__('asyncio').sleep(0.01)
assert receipt["exit_code"] == 0
`
	var code string
	switch p.observation {
	case "await":
		code = `r = await bash("/bin/sleep 0.05; printf observed")
assert not r.running and r.exit_code == 0
print("observed")`
	case "poll":
		code = waitTerminal + `r = h.poll()
assert r is not None and not r.running and r.exit_code == 0
print("polled")`
	case "output":
		code = waitTerminal + `assert h.output() == "observed"
print("output read")`
	case "tail":
		code = waitTerminal + `assert h.tail(1) == "observed"
print("tail read")`
	case "output-keyerror":
		code = waitTerminal + `__import__('stead').call("shell.output", id=h.id)["output"]`
	case "await-race":
		// Trigger completion between shell.wait (returning running=True) and
		// ShellHandle.wait()'s follow-up shell.output call.
		code = fmt.Sprintf(`import asyncio
gate = %q
h = bash(f"while [ ! -f '{gate}' ]; do /bin/sleep 0.01; done; printf raced")
orig_acall = h._acall
async def race_acall(method, **kwargs):
    res = await orig_acall(method, **kwargs)
    if method == "shell.wait":
        assert res["running"] is True
        open(gate, "w").close()
        while True:
            rec = next(x for x in await orig_acall("shell.list") if x["id"] == h.id)
            if not rec["running"]:
                break
            await asyncio.sleep(0.01)
    return res
h._acall = race_acall
r = await h.wait(yield_after=0.05)
assert r.running is True and r.exit_code is None and r.output == "raced"
print("await-race-done")`, p.gateFile)
	case "background":
		code = `h = bash("/bin/sleep 0.15; printf background")
print("background left unobserved")`
	default:
		return provider.Result{}, fmt.Errorf("unknown observation %q", p.observation)
	}
	raw, _ := json.Marshal(map[string]string{"code": code})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: "shell", Name: "python_repl", Arguments: raw}}}, nil
}

func TestObservedAwaitDoesNotWakeButBackgroundCompletionWakesExactlyOnce(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON")
	}
	cases := []struct {
		observation string
		expectWake  bool
		expectTool  string
	}{
		{observation: "await", expectWake: false, expectTool: "observed"},
		{observation: "poll", expectWake: false, expectTool: "polled"},
		{observation: "output", expectWake: true, expectTool: "output read"},
		{observation: "tail", expectWake: true, expectTool: "tail read"},
		{observation: "output-keyerror", expectWake: true, expectTool: "KeyError"},
		{observation: "await-race", expectWake: true, expectTool: "await-race-done"},
		{observation: "background", expectWake: true, expectTool: "background left unobserved"},
	}
	for _, tc := range cases {
		background := tc.observation == "background"
		t.Run(fmt.Sprint("observation=", tc.observation), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			e := taskEngine(t)
			e.Config.Python = python
			script, err := filepath.Abs("../../python/stead_repl.py")
			if err != nil {
				t.Fatal(err)
			}
			e.Config.KernelScript = script
			p := &shellCompletionProvider{
				observation: tc.observation,
				gateFile:    filepath.Join(t.TempDir(), "release.gate"),
				expectTool:  tc.expectTool,
				wake:        make(chan struct{}, 4),
				deferred:    make(chan error, 1),
			}
			e.Provider = p
			var attempts atomic.Int32
			shells, err := processes.Open(processes.Config{Root: t.TempDir(), Notify: func(ctx context.Context, event processes.Event) error {
				attempt := attempts.Add(1)
				err := e.NotifyProcess(ctx, event)
				if background && attempt == 1 {
					// Buffered: completion can arrive before the provider's tool response.
					p.deferred <- err
				}
				return err
			}})
			if err != nil {
				t.Fatal(err)
			}
			e.Processes = shells
			t.Cleanup(func() { shells.Close() })
			if err = e.Tasks.Start(ctx); err != nil {
				t.Fatal(err)
			}
			owner, err := e.StartConversation(ctx)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := e.Respond(ctx, owner, "shell task")
			if err != nil || answer != "shell turn complete" {
				t.Fatal(answer, err)
			}
			if tc.expectWake {
				select {
				case <-p.wake:
				case <-ctx.Done():
					t.Fatalf("%s did not wake owner", tc.observation)
				}
				if background && attempts.Load() < 2 {
					t.Fatal("did not exercise busy-turn deferred callback", attempts.Load())
				}
			}
			select {
			case <-p.wake:
				t.Fatal("extra completion model wake")
			case <-time.After(350 * time.Millisecond):
			}
			p.mu.Lock()
			count := p.completions
			p.mu.Unlock()
			expected := 0
			if tc.expectWake {
				expected = 1
			}
			if count != expected {
				t.Fatal("completion count", count, "expected", expected)
			}
		})
	}
}

func TestOutputOfRunningReceiptDoesNotAcknowledgeFutureCompletion(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer shells.Close()
	e.Processes = shells
	running, err := shells.Start(ctx, "owner", "printf partial; /bin/sleep 30", processes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"id": running.ID})
	if _, err = e.processCapability(ctx, "owner", "shell.output", args); err != nil {
		t.Fatal(err)
	}
	if observed, err := shells.IsObserved(ctx, "owner", running.ID); err != nil || observed {
		t.Fatalf("running shell.output observed=%v err=%v", observed, err)
	}
	killArgs, _ := json.Marshal(map[string]any{"id": running.ID, "grace_seconds": 0.1})
	if _, err = e.processCapability(ctx, "owner", "shell.kill", killArgs); err != nil {
		t.Fatal(err)
	}
	if observed, err := shells.IsObserved(ctx, "owner", running.ID); err != nil || !observed {
		t.Fatalf("shell.kill observed=%v err=%v", observed, err)
	}
}
