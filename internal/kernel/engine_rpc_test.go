package kernel_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/kernel"
	mcpclient "github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "process-monitor" {
		if err := processes.RunMonitor(context.Background(), os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type fixtureProvider func(context.Context, provider.Request) (provider.Result, error)

func (f fixtureProvider) Complete(ctx context.Context, request provider.Request) (provider.Result, error) {
	return f(ctx, request)
}

func fixtureEngine(t *testing.T, code string) (*engine.Engine, string, <-chan kernel.Result) {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "engine.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	output := make(chan kernel.Result, 1)
	p := fixtureProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
		if request.Messages[len(request.Messages)-1].Role == "tool" {
			var result kernel.Result
			if err := json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Text), &result); err != nil {
				return provider.Result{}, err
			}
			output <- result
			return provider.Result{Text: "done"}, nil
		}
		arguments, _ := json.Marshal(map[string]string{"code": code})
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "fixture", Name: "python_repl", Arguments: arguments}}}, nil
	})
	e := &engine.Engine{Store: db, Provider: p, Config: engine.Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, id, output
}

func engineMCPFixture(t *testing.T, callback func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error)) *mcpclient.Manager {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "async-engine-fixture", Version: "1"}, &sdk.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	server.AddTool(&sdk.Tool{Name: "wait", InputSchema: map[string]any{"type": "object"}}, callback)
	httpServer := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(httpServer.Close)
	home := t.TempDir()
	raw, _ := json.Marshal(mcpclient.Config{MCPServers: map[string]mcpclient.ServerConfig{"fixture": {Transport: "http", URL: httpServer.URL}}})
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	manager := mcpclient.New(home)
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

func TestEngineDescribeUsesMethodPayloadThroughRealKernel(t *testing.T) {
	e, id, output := fixtureEngine(t, `description = stead.describe('shell.wait')
assert description['name'] == 'shell.wait'
assert 'yield_seconds' in description['arguments']
other = await stead.acall('capabilities.describe', method='memory.write')
assert other['name'] == 'memory.write'
'described'`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.Respond(ctx, id, "describe"); err != nil {
		t.Fatal(err)
	}
	result := <-output
	if result.Error != "" || result.Value != "'described'" {
		t.Fatalf("%+v", result)
	}
}

func TestEngineConcurrentMCPAndManagedShellAwait(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "python-after-shell")
	code := fmt.Sprintf(`import asyncio
from pathlib import Path
handle = bash("/bin/sleep 0.05; printf shell-done")
async def finish_shell():
    result = await handle
    assert not result.running
    Path(%q).write_text(result.output)
    return result.output
remote, output = await asyncio.gather(stead.a.mcp.call_tool(connection_id='fixture', tool='wait'), finish_shell())
assert output == 'shell-done'
'overlapped'`, marker)
	e, id, output := fixtureEngine(t, code)
	service, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	e.Processes = service
	e.MCP = engineMCPFixture(t, func(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			if data, err := os.ReadFile(marker); err == nil && string(data) == "shell-done" {
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "remote complete"}}}, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-tick.C:
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := e.Respond(ctx, id, "overlap"); err != nil {
		t.Fatal(err)
	}
	result := <-output
	if result.Error != "" || result.Value != "'overlapped'" {
		t.Fatalf("%+v", result)
	}
}

func TestEngineCancelConcurrentMCPAndManagedShellAwait(t *testing.T) {
	e, id, _ := fixtureEngine(t, `import asyncio
handle = bash('/bin/sleep 30')
await asyncio.gather(stead.a.mcp.call_tool(connection_id='fixture', tool='wait'), handle.wait())`)
	service, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	e.Processes = service
	remoteStarted := make(chan struct{})
	remoteStopped := make(chan struct{})
	e.MCP = engineMCPFixture(t, func(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		close(remoteStarted)
		<-ctx.Done()
		close(remoteStopped)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, id, "cancel concurrent operations"); done <- err }()
	select {
	case <-remoteStarted:
	case <-ctx.Done():
		t.Fatal("MCP callback did not start")
	}
	if err := e.Cancel(id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("cancel stuck")
	}
	select {
	case <-remoteStopped:
	case <-ctx.Done():
		t.Fatal("remote callback context not canceled")
	}
	handles, err := service.List(context.Background(), id)
	if err != nil || len(handles) != 1 || handles[0].Running {
		t.Fatalf("%+v %v", handles, err)
	}
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.Role == "tool" && strings.Contains(message.Text, "overlapped") {
			t.Fatal("canceled tool published success")
		}
	}
}

func TestEngineCompactionAndShellWaitOverlap(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "shell-released-provider")
	code := fmt.Sprintf(`import asyncio
from pathlib import Path
handle = bash('/bin/sleep 0.05; printf ready')
async def finish_shell():
    result = await handle
    Path(%q).write_text(result.output)
    return result.output
results = await asyncio.gather(stead.a.context.compact(), finish_shell())
assert results[1] == 'ready'
'concurrent control calls'`, marker)
	e, id, output := fixtureEngine(t, code)
	baseProvider := e.Provider
	entered := make(chan string, 2)
	e.Provider = fixtureProvider(func(ctx context.Context, request provider.Request) (provider.Result, error) {
		if !request.ToolsDisabled {
			return baseProvider.Complete(ctx, request)
		}
		entered <- request.System
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return provider.Result{}, ctx.Err()
			case <-tick.C:
			}
		}
		return provider.Result{Text: "Earlier context summarized without actions."}, nil
	})
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	service, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	e.Processes = service
	for _, message := range []store.Message{{Role: "user", Text: "earlier question"}, {Role: "assistant", Text: strings.Repeat("earlier answer ", 2500)}, {Role: "user", Text: "second question"}, {Role: "assistant", Text: "second answer"}} {
		if err := e.Store.Append(context.Background(), id, message); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.Respond(ctx, id, "concurrent control calls"); err != nil {
		t.Fatal(err)
	}
	result := <-output
	if result.Error != "" || result.Value != "'concurrent control calls'" {
		t.Fatalf("%+v", result)
	}
	if len(entered) < 1 {
		t.Fatal("compaction did not invoke tools-disabled provider")
	}
}

func TestEngineConcurrentMemoryWritesAndSyncSkillImport(t *testing.T) {
	e, id, output := fixtureEngine(t, `import asyncio
first = asyncio.create_task(stead.a.memory.write(path='deferred/one.md', content='first', message='Write one'))
second = asyncio.create_task(stead.a.memory.write(path='deferred/two.md', content='second', message='Write two'))
await asyncio.sleep(0)
skill = stead.load_skill('concurrent-skill')
assert await skill.run('imported') == 'imported'
await asyncio.gather(first, second)
'imported and committed'`)
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	manager, err := skills.New(skills.Config{AgentHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Scaffold("concurrent-skill", "Concurrent import fixture", true); err != nil {
		t.Fatal(err)
	}
	e.Skills = manager
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := e.Respond(ctx, id, "import while committing"); err != nil {
		t.Fatal(err)
	}
	result := <-output
	if result.Error != "" || result.Value != "'imported and committed'" {
		t.Fatalf("%+v", result)
	}
	for path, want := range map[string]string{"deferred/one.md": "first", "deferred/two.md": "second"} {
		value, err := mem.Read(ctx, path)
		if err != nil || value != want {
			t.Fatal(path, value, err)
		}
	}
}
