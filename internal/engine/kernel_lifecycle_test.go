package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

func lifecycleEngine(t *testing.T) (*Engine, context.Context) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	e := &Engine{Store: db, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test", MaxKernels: 2, KernelIdleTimeout: time.Minute}}
	t.Cleanup(func() { cancel(); e.Close(); db.Close() })
	return e, ctx
}

func lifecycleCell(t *testing.T, ctx context.Context, e *Engine, id, code string) kernel.Result {
	t.Helper()
	s := e.get(id)
	s.gate <- struct{}{}
	defer func() { e.TouchKernel(id); <-s.gate }()
	if err := e.ensureKernel(ctx, id, s, e.Config); err != nil {
		t.Fatal(err)
	}
	result, err := s.kernel.Execute(ctx, code)
	if err != nil || result.Error != "" {
		t.Fatalf("cell failed: %+v %v", result, err)
	}
	return result
}

func lifecycleAge(e *Engine, id string, age time.Duration) {
	s := e.get(id)
	e.mu.Lock()
	s.lastUsed = time.Now().Add(-age)
	e.mu.Unlock()
}

func lifecycleResident(e *Engine, id string) bool {
	s := e.get(id)
	e.kernelMu.Lock()
	defer e.kernelMu.Unlock()
	return s.kernel != nil
}

type lifecycleProvider struct {
	codes  map[string]string
	system string
}

func (p *lifecycleProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.system = r.System
	last := r.Messages[len(r.Messages)-1]
	if last.Role == "tool" {
		return provider.Result{Text: "done"}, nil
	}
	code, ok := p.codes[last.Text]
	if !ok {
		return provider.Result{}, fmt.Errorf("unexpected lifecycle input %q", last.Text)
	}
	args, _ := json.Marshal(map[string]string{"code": code})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: last.Text, Name: "python_repl", Arguments: args}}}, nil
}

func TestRealKernelIdleEvictionRestoresDataWithoutReplay(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	marker := filepath.Join(t.TempDir(), "executions")
	p := &lifecycleProvider{codes: map[string]string{
		"seed":  fmt.Sprintf("with open(%q, 'a') as f: f.write('once\\n')\nanswer = {'value': 42}\nunsupported = lambda: 99", marker),
		"check": "assert answer == {'value': 42}\nassert 'unsupported' not in globals()",
	}}
	e.Provider = p
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "seed"); err != nil {
		t.Fatal(err)
	}
	// Change data after the normal per-cell checkpoint. Eviction must save the
	// current namespace, not merely rely on an older checkpoint being present.
	lifecycleCell(t, ctx, e, id, "answer['value'] = 43")
	lifecycleAge(e, id, 2*time.Minute)
	count, err := e.EvictIdleKernels(ctx)
	if err != nil || count != 1 || lifecycleResident(e, id) {
		t.Fatalf("eviction count=%d resident=%v error=%v", count, lifecycleResident(e, id), err)
	}
	data, err := e.Store.GetState(ctx, "kernel/"+id)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint kernel.Checkpoint
	if err = json.Unmarshal(data, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(checkpoint.Omitted, "unsupported") || string(checkpoint.Variables["answer"]) != `{"value":43}` {
		t.Fatalf("checkpoint did not capture data and omissions: %+v", checkpoint)
	}
	p.codes["check"] = "assert answer == {'value': 43}\nassert 'unsupported' not in globals()"
	if _, err = e.Respond(ctx, id, "check"); err != nil {
		t.Fatal(err)
	}
	messages, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	for _, message := range messages {
		if message.Role == "tool" {
			var result struct {
				kernel.Result
				HostNotice string `json:"host_notice"`
			}
			if err = json.Unmarshal([]byte(message.Text), &result); err != nil || result.Error != "" {
				t.Fatalf("restore cell failed: %+v %v", result, err)
			}
			if result.HostNotice != "" {
				notices = append(notices, result.HostNotice)
			}
		}
	}
	// Only the first cell of the restored kernel reports the restore; host names are not losses.
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[python-state-restored]") || !strings.Contains(notices[0], "Restored names: answer.") ||
		!strings.Contains(notices[0], "re-create them if needed): f, unsupported.") || strings.Contains(p.system, "unsupported") {
		t.Fatalf("restore notice %q", notices)
	}
	contents, err := os.ReadFile(marker)
	if err != nil || string(contents) != "once\n" {
		t.Fatalf("cell replayed or lost its original effect: %q %v", contents, err)
	}
	if count, err = e.EvictIdleKernels(ctx); err != nil || count != 0 {
		t.Fatalf("recently used kernel evicted: %d %v", count, err)
	}
}

func TestRealKernelCapacityEvictsLeastRecentlyUsedIdleKernel(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	e.Config.KernelIdleTimeout = time.Hour
	lifecycleCell(t, ctx, e, "oldest", "value = 1")
	lifecycleCell(t, ctx, e, "newer", "value = 2")
	lifecycleAge(e, "oldest", 2*time.Minute)
	lifecycleAge(e, "newer", time.Minute)
	lifecycleCell(t, ctx, e, "incoming", "value = 3")
	if lifecycleResident(e, "oldest") || !lifecycleResident(e, "newer") || !lifecycleResident(e, "incoming") {
		t.Fatal("capacity admission did not evict only the least-recently-used idle kernel")
	}
	e.kernelMu.Lock()
	count := e.liveKernelsLocked()
	e.kernelMu.Unlock()
	if count != e.Config.MaxKernels {
		t.Fatalf("live kernels %d exceed or do not fill configured capacity %d", count, e.Config.MaxKernels)
	}
	data, err := e.Store.GetState(ctx, "kernel/oldest")
	if err != nil || len(data) == 0 {
		t.Fatalf("capacity eviction did not persist victim: %s %v", data, err)
	}
}

func TestRealKernelActiveCellProtectedAndOverflowIsBusy(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	e.Config.MaxKernels = 1
	lifecycleCell(t, ctx, e, "parent", "value = 42")
	lifecycleAge(e, "parent", 2*time.Minute)
	s := e.get("parent")
	s.gate <- struct{}{}
	started, release := make(chan struct{}), make(chan struct{})
	s.kernel.SetHandler(func(callCtx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		close(started)
		select {
		case <-release:
			return json.RawMessage(`true`), nil
		case <-callCtx.Done():
			return nil, callCtx.Err()
		}
	})
	done := make(chan error, 1)
	go func() {
		result, err := s.kernel.Execute(ctx, "import stead\nstead.call('test.wait')\nassert value == 42")
		if err == nil && result.Error != "" {
			err = errors.New(result.Error)
		}
		e.TouchKernel("parent")
		<-s.gate
		done <- err
	}()
	defer close(release)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("active cell did not reach host callback")
	}
	if count, err := e.EvictIdleKernels(ctx); count != 0 || err != nil {
		t.Fatalf("active cell considered idle: %d %v", count, err)
	}
	child := e.get("child")
	child.gate <- struct{}{}
	err := e.ensureKernel(ctx, "child", child, e.Config)
	<-child.gate
	if !errors.Is(err, ErrKernelBusy) || lifecycleResident(e, "child") {
		t.Fatalf("all-active capacity did not reject immediately: %v", err)
	}
	// Release via a separate channel send so the deferred close remains safe.
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("eviction interrupted active cell: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("active cell failed to finish")
	}
}

func TestRealKernelEvictionPersistenceFailureRetainsNamespace(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	lifecycleCell(t, ctx, e, "owner", "answer = 42")
	lifecycleAge(e, "owner", 2*time.Minute)
	if err := e.Store.Close(); err != nil {
		t.Fatal(err)
	}
	count, err := e.EvictIdleKernels(ctx)
	if count != 0 || err == nil || !lifecycleResident(e, "owner") {
		t.Fatalf("failed persistence reported eviction or discarded live state: count=%d err=%v", count, err)
	}
	lifecycleCell(t, ctx, e, "owner", "assert answer == 42")
}

func TestRealKernelConcurrentAdmissionRespectsCapacity(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	const attempts = 8
	start, release := make(chan struct{}), make(chan struct{})
	results := make(chan error, attempts)
	finished := make(chan struct{}, attempts)
	for i := range attempts {
		go func() {
			id := fmt.Sprintf("concurrent-%d", i)
			s := e.get(id)
			s.gate <- struct{}{}
			<-start
			err := e.ensureKernel(ctx, id, s, e.Config)
			results <- err
			<-release
			e.TouchKernel(id)
			<-s.gate
			finished <- struct{}{}
		}()
	}
	close(start)
	successes, busy := 0, 0
	for range attempts {
		select {
		case err := <-results:
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrKernelBusy):
				busy++
			default:
				t.Errorf("unexpected concurrent admission error: %v", err)
			}
		case <-ctx.Done():
			close(release)
			t.Fatal("concurrent admission waited for active slots")
		}
	}
	close(release)
	for range attempts {
		<-finished
	}
	if successes != e.Config.MaxKernels || busy != attempts-e.Config.MaxKernels {
		t.Fatalf("concurrent admission success=%d busy=%d, capacity=%d", successes, busy, e.Config.MaxKernels)
	}
}

func TestRealKernelCloseRejectsFutureKernelAdmission(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	lifecycleCell(t, ctx, e, "existing", "answer = 42")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"existing", "new-after-close"} {
		s := e.get(id)
		s.gate <- struct{}{}
		err := e.ensureKernel(ctx, id, s, e.Config)
		<-s.gate
		if err == nil || lifecycleResident(e, id) {
			t.Fatalf("closed engine admitted kernel %s: %v", id, err)
		}
	}
}

func TestRealKernelCloseWaitsForActiveCellGate(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	lifecycleCell(t, ctx, e, "active-close", "answer = 42")
	s := e.get("active-close")
	s.gate <- struct{}{}
	closing := make(chan error, 1)
	s.kernel.SetHandler(func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		go func() { closing <- e.Close() }()
		// Synchronize with Close setting its closed fence. Close must remain
		// blocked on our conversation gate instead of closing this worker.
		for {
			e.mu.Lock()
			closed := e.closed
			e.mu.Unlock()
			if closed {
				break
			}
			runtime.Gosched()
		}
		return json.RawMessage(`true`), nil
	})
	result, err := s.kernel.Execute(ctx, "import stead\nstead.call('test.close')\nassert answer == 42")
	<-s.gate
	if err != nil || result.Error != "" {
		t.Fatalf("Close interrupted gate-owned cell: %+v %v", result, err)
	}
	select {
	case err := <-closing:
		if err != nil || lifecycleResident(e, "active-close") {
			t.Fatalf("Close failed to remove released kernel: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Close did not finish after active gate released")
	}
}

func TestKernelRestoreFailureIsNotExecutedNotInterrupted(t *testing.T) {
	for stage, checkpoint := range map[string]string{
		kernelStageCheckpointDecode: `{"variables":[]}`,
		kernelStageRestore:          `{"version":1,"variables":{"__builtins__":"secret-value"},"omitted":[]}`,
	} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			var seen []provider.Message
			p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
				if len(seen) == 0 && r.Messages[len(r.Messages)-1].Text == "first" {
					return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("a", `print(1)`), reviewCell("b", `print(2)`)}}, nil
				}
				seen = r.Messages
				return provider.Result{Text: "done"}, nil
			})
			e, id := reviewEngine(t, p)
			if err := e.Store.PutState(ctx, "kernel/"+id, json.RawMessage(checkpoint)); err != nil {
				t.Fatal(err)
			}
			var failure *RunFailure
			if _, err := e.Respond(ctx, id, "first"); !errors.As(err, &failure) || failure.RunFailure() != store.FailureKernelStart {
				t.Fatalf("first run error = %v", err)
			}
			if _, err := e.Respond(ctx, id, "second"); err != nil {
				t.Fatal(err)
			}
			results := map[string]string{}
			for _, m := range seen {
				if m.Role == "tool" {
					results[m.ToolCallID] = m.Text
				}
			}
			for _, call := range []string{"a", "b"} {
				var result struct{ Error, Stage string }
				if err := json.Unmarshal([]byte(results[call]), &result); err != nil {
					t.Fatalf("call %s result %q: %v", call, results[call], err)
				}
				if result.Stage != stage || !strings.HasPrefix(result.Error, "Python cell was NOT executed: ") ||
					strings.Contains(results[call], "interrupted") || strings.Contains(results[call], "secret-value") || strings.Contains(results[call], id) {
					t.Fatalf("call %s result = %s", call, results[call])
				}
			}
			if data, err := e.Store.GetState(ctx, "kernel/"+id); err != nil || string(data) != checkpoint {
				t.Fatalf("checkpoint = %s, %v", data, err)
			}
		})
	}
}

func TestRestoreNoticeSeparatesWhatCameBack(t *testing.T) {
	e, ctx := lifecycleEngine(t)
	lifecycleCell(t, ctx, e, "c", "import json, sys\nfrom pathlib import Path\nroot = Path('/srv')\ndata = 1\ndef helper(): pass")
	lifecycleAge(e, "c", 2*time.Minute)
	if count, err := e.EvictIdleKernels(ctx); count != 1 || err != nil {
		t.Fatal(count, err)
	}
	// A Python that lost a module costs one name, and the notice says so.
	saved, err := e.Store.GetState(ctx, "kernel/c")
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(saved), `"bindings":{`, `"bindings":{"old":{"module":"asynchat"},`, 1)
	if err = e.Store.PutState(ctx, "kernel/c", []byte(changed)); err != nil {
		t.Fatal(err)
	}
	lifecycleCell(t, ctx, e, "c", "assert json.loads('1') == data and str(root) == '/srv'")
	want := "[python-state-restored] The Python kernel was restarted before this cell (idle or capacity eviction, crash, or host restart) and its data checkpoint was restored. " +
		"Restored names: data. Standard-library imports and paths bound again: Path, json, root, sys. " +
		"Not restored (functions, classes, modules, objects or oversized values; re-create them if needed): helper, old. " +
		"os.chdir, os.environ and changes inside modules were reset. No earlier cell was replayed."
	if notice := takeRestoreNotice(e.get("c"), skills.Catalog{}); notice != want {
		t.Fatalf("notice %q", notice)
	}
	if notice := restoreNotice(kernel.Checkpoint{}, skills.Catalog{}); strings.Contains(notice, "bound again") {
		t.Fatalf("notice without bindings %q", notice)
	}
}
