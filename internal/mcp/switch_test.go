package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// addWait adds a tool that says that it runs by creating the file "started" and
// ends when the file "end" exists. Its result is the process it ran in.
func addWait(s *sdk.Server) {
	s.AddTool(&sdk.Tool{Name: "wait", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args struct{ Started, End string }
		if e := json.Unmarshal(r.Params.Arguments, &args); e != nil {
			return nil, e
		}
		if e := os.WriteFile(args.Started, nil, 0600); e != nil {
			return nil, e
		}
		for ctx.Err() == nil {
			if _, e := os.Stat(args.End); e == nil {
				return &sdk.CallToolResult{StructuredContent: map[string]any{"pid": os.Getpid()}}, nil
			}
			time.Sleep(5 * time.Millisecond)
		}
		return nil, ctx.Err()
	})
}

func stdioFixture(t *testing.T) ServerConfig {
	t.Helper()
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	return ServerConfig{Transport: "stdio", Command: exe, Args: []string{"-test.run=^TestStdioFixtureProcess$"}, Env: map[string]string{"MCP_FIXTURE_MODE": "1", "MCP_EXPLICIT_SECRET": "explicit-private-token"}}
}

func ownerTools(t *testing.T, m *Manager, id string) Inventory {
	t.Helper()
	inventory, e := m.OwnerTools(context.Background(), id)
	if e != nil {
		t.Fatal(e)
	}
	return inventory
}

// states is each tool as "+" on, "-" off or "?" new.
func (i Inventory) states() string {
	var out []string
	for _, t := range i.Tools {
		mark := map[bool]string{true: "+", false: "-"}[t.On]
		if t.New {
			mark = "?"
		}
		out = append(out, mark+t.Name)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func connectionRevision(t *testing.T, m *Manager, id string) string {
	t.Helper()
	rows, e := m.ListConnections(context.Background(), false)
	if e != nil {
		t.Fatal(e)
	}
	for _, row := range rows {
		if row.ConnectionID == id {
			return row.Revision
		}
	}
	t.Fatalf("no connection %s", id)
	return ""
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

// A switch never stops a running call: it ends normally in the same process,
// and every call that has not begun by then is refused, also one that waits.
func TestSwitchLeavesTheRunningCall(t *testing.T) {
	for _, transport := range []string{"stdio", "http"} {
		for _, what := range []string{"tool", "server"} {
			t.Run(transport+" "+what, func(t *testing.T) {
				m, home := newManager(t)
				cfg := stdioFixture(t)
				if transport == "http" {
					s := fixtureServer()
					addWait(s)
					cfg = ServerConfig{Transport: "http", URL: httpFixture(t, s).URL}
				}
				writeConfig(t, home, map[string]ServerConfig{"fixture": cfg})
				ctx := context.Background()
				w := Switch{Connection: "fixture", Tool: "wait", Revision: ownerTools(t, m, "fixture").Revision}
				if what == "server" {
					w = Switch{Connection: "fixture", Revision: connectionRevision(t, m, "fixture")}
				}
				first, _, e := m.stateRef("fixture")
				if e != nil {
					t.Fatal(e)
				}
				started, end := filepath.Join(home, "started"), filepath.Join(home, "end")
				call := func() chan any {
					done := make(chan any, 1)
					go func() {
						v, e := m.CallTool(ctx, "fixture", "wait", map[string]any{"started": started, "end": end})
						if e != nil {
							v = e
						}
						done <- v
					}()
					return done
				}
				running := call()
				waitFor(t, "running call", func() bool { _, e := os.Stat(started); return e == nil })
				waiting := call()
				time.Sleep(20 * time.Millisecond) // it waits for the running one
				if e := m.Switch(w); e != nil {
					t.Fatal(e)
				}
				_, e = m.CallTool(waitContext(t), "fixture", "wait", nil)
				if what == "server" {
					kind(t, e, "PermissionError")
				} else {
					kind(t, e, "McpCancelled") // behind the running one
				}
				// Other reads of the configuration must not stop it either.
				if _, e = m.ListConnections(ctx, true); e != nil {
					t.Fatal(e)
				}
				select {
				case v := <-running:
					t.Fatalf("the switch ended the call: %v", v)
				case <-time.After(700 * time.Millisecond): // longer than a stdio server is given to stop
				}
				if e = os.WriteFile(end, nil, 0600); e != nil {
					t.Fatal(e)
				}
				got, ok := (<-running).(map[string]any)
				if !ok || got["pid"] == nil {
					t.Fatalf("running call: %v", got)
				}
				refused, _ := (<-waiting).(error)
				kind(t, refused, "PermissionError")
				_, e = m.CallTool(ctx, "fixture", "wait", nil)
				kind(t, e, "PermissionError")
				if what == "server" {
					waitFor(t, "end of the server", func() bool {
						<-first.gate
						defer release(first)
						return first.session == nil
					})
					if e = m.Switch(Switch{Connection: "fixture", On: true, Revision: connectionRevision(t, m, "fixture")}); e != nil {
						t.Fatal(e)
					}
				} else if e = m.Switch(Switch{Connection: "fixture", Tool: "wait", On: true, Revision: ownerTools(t, m, "fixture").Revision}); e != nil {
					t.Fatal(e)
				}
				v, e := m.CallTool(ctx, "fixture", "wait", map[string]any{"started": started, "end": end})
				if e != nil {
					t.Fatal(e)
				}
				if same := v.(map[string]any)["pid"] == got["pid"]; what == "tool" && !same {
					t.Fatal("the switch of a tool restarted the server")
				}
			})
		}
	}
}

func waitContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

// A server that is switched off during a call still ends with the daemon.
func TestCloseEndsACallOfAServerThatIsOff(t *testing.T) {
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"fixture": stdioFixture(t)})
	started := filepath.Join(home, "started")
	done := make(chan error, 1)
	go func() {
		_, e := m.CallTool(context.Background(), "fixture", "wait", map[string]any{"started": started, "end": filepath.Join(home, "never")})
		done <- e
	}()
	waitFor(t, "running call", func() bool { _, e := os.Stat(started); return e == nil })
	if e := m.Switch(Switch{Connection: "fixture", Revision: connectionRevision(t, m, "fixture")}); e != nil {
		t.Fatal(e)
	}
	closed := make(chan struct{})
	go func() { _ = m.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close waited for the call")
	}
	if e := <-done; e == nil {
		t.Fatal("the call ended normally")
	}
}

// groupServer has tools with dots; names can grow while it runs.
func groupServer(t *testing.T, names ...string) (*sdk.Server, string) {
	s := sdk.NewServer(&sdk.Implementation{Name: "groups", Version: "1"}, nil)
	for _, name := range names {
		addNamed(s, name, nil)
	}
	return s, httpFixture(t, s).URL
}
func addNamed(s *sdk.Server, name string, hints *sdk.ToolAnnotations) {
	s.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: hints}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})
}

// The policy of v0.2.37, copied: an owner who goes back to it keeps the choices.
type config0237 struct {
	MCPServers map[string]struct {
		Disabled      bool     `json:"disabled,omitempty"`
		EnabledTools  []string `json:"enabledTools"`
		DisabledTools []string `json:"disabledTools,omitempty"`
	} `json:"mcpServers"`
}

func states0237(t *testing.T, home, id string, names []string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(home, "mcp.json"))
	if e != nil {
		t.Fatal(e)
	}
	var c config0237
	if e = json.Unmarshal(b, &c); e != nil {
		t.Fatal(e)
	}
	cfg := c.MCPServers[id]
	allowed := func(name string) bool {
		for _, n := range cfg.DisabledTools {
			if n == name || n == "*" {
				return false
			}
		}
		if cfg.EnabledTools == nil {
			return true
		}
		for _, n := range cfg.EnabledTools {
			if n == name || n == "*" {
				return true
			}
		}
		return false
	}
	var out []string
	for _, name := range names {
		out = append(out, map[bool]string{true: "+", false: "-"}[allowed(name) && !cfg.Disabled]+name)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestSwitchToolsGroupsAndNewTools(t *testing.T) {
	s, url := groupServer(t, "a.one", "a.two", "b.one", "plain")
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}})
	set := func(w Switch) {
		t.Helper()
		w.Connection = "x"
		if w.Revision = ownerTools(t, m, "x").Revision; w.Tool == "" && w.Group == "" {
			w.Revision = connectionRevision(t, m, "x")
		}
		if e := m.Switch(w); e != nil {
			t.Fatal(e)
		}
	}
	names := []string{"a.one", "a.two", "b.one", "plain"}
	check := func(want string) {
		t.Helper()
		if got := ownerTools(t, m, "x").states(); got != want {
			t.Fatalf("tools %q, want %q", got, want)
		}
		if got := states0237(t, home, "x", names); got != strings.ReplaceAll(want, "?", "-") && !strings.Contains(want, "?") {
			t.Fatalf("v0.2.37 reads %q, want %q", got, want)
		}
		usable, e := m.ListTools(context.Background(), "x")
		if e != nil || len(usable) != strings.Count(want, "+") {
			t.Fatalf("the agent sees %d tools, want %q: %v", len(usable), want, e)
		}
	}
	check("+a.one +a.two +b.one +plain")
	set(Switch{Tool: "plain"})
	check("+a.one +a.two +b.one -plain")
	set(Switch{Group: "a"})
	check("+b.one -a.one -a.two -plain")
	set(Switch{Tool: "a.two", On: true})
	check("+a.two +b.one -a.one -plain")

	// A tool that appears later is off and new, here and for v0.2.37.
	addNamed(s, "a.three", nil)
	names = append(names, "a.three")
	check("+a.two +b.one -a.one -plain ?a.three")
	if got := states0237(t, home, "x", names); got != "+a.two +b.one -a.one -a.three -plain" {
		t.Fatalf("v0.2.37 reads %q", got)
	}
	_, e := m.CallTool(context.Background(), "x", "a.three", nil)
	kind(t, e, "PermissionError")
	rows, e := m.ListConnections(context.Background(), false)
	if e != nil || rows[0].ToolCount != 2 {
		t.Fatalf("counts %+v %v", rows, e)
	}
	// The next choice on the server settles it.
	set(Switch{Tool: "b.one"})
	check("+a.two -a.one -a.three -b.one -plain")
	set(Switch{Group: "a", On: true})
	check("+a.one +a.three +a.two -b.one -plain")

	// The server's own switch keeps the choices.
	set(Switch{})
	if got := states0237(t, home, "x", []string{"a.one"}); got != "-a.one" {
		t.Fatalf("v0.2.37 reads %q", got)
	}
	_, e = m.OwnerTools(context.Background(), "x")
	kind(t, e, "PermissionError")
	set2 := Switch{Connection: "x", On: true, Revision: connectionRevision(t, m, "x")}
	if e = m.Switch(set2); e != nil {
		t.Fatal(e)
	}
	check("+a.one +a.three +a.two -b.one -plain")

	// A chosen tool that is away for a while comes back as it was chosen.
	s.RemoveTools("a.one", "b.one")
	set(Switch{Tool: "plain", On: true})
	addNamed(s, "a.one", nil)
	addNamed(s, "b.one", nil)
	check("+a.one +a.three +a.two +plain -b.one")
}

func TestSwitchReadsHandWrittenChoices(t *testing.T) {
	_, url := groupServer(t, "a", "b", "c")
	for _, c := range []struct {
		name              string
		enabled, disabled []string
		before, after     string // after turning b on
	}{
		{"no lists", nil, nil, "+a +b +c", "+a +b +c"},
		{"star", []string{"*"}, nil, "+a +b +c", "+a +b +c"},
		{"only allowed", []string{"a"}, nil, "+a -b -c", "+a +b -c"},
		{"nothing allowed", []string{}, nil, "-a -b -c", "+b -a -c"},
		{"only refused", nil, []string{"b"}, "+a +c -b", "+a +b +c"},
		{"all refused", []string{"a"}, []string{"*"}, "-a -b -c", "+b -a -c"},
		{"both", []string{"a", "b"}, []string{"b"}, "+a -b ?c", "+a +b -c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url, EnabledTools: c.enabled, DisabledTools: c.disabled}})
			inventory := ownerTools(t, m, "x")
			if inventory.states() != c.before {
				t.Fatalf("before %q, want %q", inventory.states(), c.before)
			}
			if e := m.Switch(Switch{Connection: "x", Tool: "b", On: true, Revision: inventory.Revision}); e != nil {
				t.Fatal(e)
			}
			if got := ownerTools(t, m, "x").states(); got != c.after {
				t.Fatalf("after %q, want %q", got, c.after)
			}
		})
	}
}

// A request that is repeated because its answer was lost never undoes a newer choice.
func TestSwitchRefusesAnOldRevision(t *testing.T) {
	s, url := groupServer(t, "a", "b")
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}})
	set := func(w Switch, want string) {
		t.Helper()
		if e := m.Switch(w); want == "" && e != nil {
			t.Fatal(e)
		} else if want != "" {
			kind(t, e, want)
		}
	}
	tool := Switch{Connection: "x", Tool: "a", Revision: ownerTools(t, m, "x").Revision}
	server := Switch{Connection: "x", Revision: connectionRevision(t, m, "x")}
	set(tool, "")
	set(tool, "McpConflict")
	set(server, "McpConflict")
	set(Switch{Connection: "x", Tool: "a", On: true, Revision: ownerTools(t, m, "x").Revision}, "")
	set(tool, "McpConflict") // the same choices as at first, but chosen again
	if got := ownerTools(t, m, "x").states(); got != "+a +b" {
		t.Fatalf("tools %q", got)
	}

	fresh := Switch{Connection: "x", Tool: "a", Revision: ownerTools(t, m, "x").Revision}
	addNamed(s, "c", nil)
	if _, e := m.ListTools(context.Background(), "x"); e != nil {
		t.Fatal(e)
	}
	set(fresh, "McpConflict") // the owner has not seen c

	fresh.Revision = ownerTools(t, m, "x").Revision
	other := New(home) // a daemon that started again
	defer other.Close()
	_ = ownerTools(t, other, "x")
	kind(t, other.Switch(fresh), "McpConflict")
	set(Switch{Connection: "x", Tool: "nothing", Revision: fresh.Revision}, "KeyError")
	set(Switch{Connection: "y", Revision: fresh.Revision}, "KeyError")

	// By hand, between the owner's look and his click.
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url, EnabledTools: []string{"a"}}})
	set(fresh, "McpConflict")
	if got := ownerTools(t, m, "x").states(); got != "+a -b -c" {
		t.Fatalf("tools %q", got)
	}
}

func TestSwitchesAtTheSameTime(t *testing.T) {
	_, url := groupServer(t, "a", "b")
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}})
	revision := ownerTools(t, m, "x").Revision
	var done atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if m.Switch(Switch{Connection: "x", Tool: []string{"a", "b"}[i%2], Revision: revision}) == nil {
				done.Add(1)
			}
			_, _ = m.ListConnections(context.Background(), false)
		})
	}
	wg.Wait()
	if done.Load() != 1 {
		t.Fatalf("%d switches applied on one revision", done.Load())
	}
}

func TestSwitchKeepsTheOwnersFile(t *testing.T) {
	_, url := groupServer(t, "a", "b")
	m, home := newManager(t)
	elsewhere := t.TempDir()
	target, link := filepath.Join(elsewhere, "shared.json"), filepath.Join(home, "mcp.json")
	const before = `{"$note": "a <b> & c", "MCPSERVERS": {
  "z": {"transport": "http", "url": "%[1]s?x=1&y=2", "mine": 1.50},
  "x": {"later": {"b": 1, "a": [1, 2]}, "EnabledTools": null, "enabledTools": ["*"], "url": "%[1]s", "transport": "http"},
  "a": {"transport": "http", "url": "%[1]s"}}, "catalog": null}`
	if e := os.WriteFile(target, fmt.Appendf(nil, before, url), 0640); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(target, 0640); e != nil { // whatever the umask
		t.Fatal(e)
	}
	if e := os.Symlink(target, link); e != nil {
		t.Fatal(e)
	}
	if e := m.Switch(Switch{Connection: "x", Tool: "b", Revision: ownerTools(t, m, "x").Revision}); e != nil {
		t.Fatal(e)
	}
	if e := m.Switch(Switch{Connection: "z", Revision: connectionRevision(t, m, "z")}); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(target)
	if e != nil {
		t.Fatal(e)
	}
	const after = `{
  "$note": "a <b> & c",
  "MCPSERVERS": {
    "z": {
      "transport": "http",
      "url": "%[1]s?x=1&y=2",
      "mine": 1.50,
      "disabled": true
    },
    "x": {
      "later": {
        "b": 1,
        "a": [
          1,
          2
        ]
      },
      "EnabledTools": null,
      "enabledTools": [
        "a"
      ],
      "url": "%[1]s",
      "transport": "http",
      "disabledTools": [
        "b"
      ]
    },
    "a": {
      "transport": "http",
      "url": "%[1]s"
    }
  },
  "catalog": null
}
`
	if want := fmt.Sprintf(after, url); string(b) != want {
		t.Fatalf("file:\n%s\nwant:\n%s", b, want)
	}
	info, e := os.Stat(target)
	if e != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("mode %v %v", info.Mode(), e)
	}
	if got, e := os.Readlink(link); e != nil || got != target {
		t.Fatalf("link %q %v", got, e)
	}
	if left, _ := filepath.Glob(filepath.Join(elsewhere, "*")); !reflect.DeepEqual(left, []string{target}) {
		t.Fatalf("left behind: %v", left)
	}

	// A write that is not possible changes nothing and says so.
	if os.Geteuid() != 0 {
		if e = os.Chmod(elsewhere, 0500); e != nil {
			t.Fatal(e)
		}
		defer os.Chmod(elsewhere, 0700)
		kind(t, m.Switch(Switch{Connection: "z", On: true, Revision: connectionRevision(t, m, "z")}), "McpConfigError")
		if now, _ := os.ReadFile(target); string(now) != string(b) {
			t.Fatal("a failed switch changed the file")
		}
	}
}

func TestReplaceFileRefusesAnEditInBetween(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if e := os.WriteFile(path, []byte("new"), 0600); e != nil {
		t.Fatal(e)
	}
	kind(t, replaceFile(path, []byte("old"), []byte("mine")), "McpConflict")
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Fatalf("file %q", b)
	}
}

// What the server says about its tools, and nothing it did not say.
func TestToolEffects(t *testing.T) {
	yes, no := true, false
	s, url := groupServer(t, "silent")
	addNamed(s, "reads", &sdk.ToolAnnotations{ReadOnlyHint: true})
	addNamed(s, "deletes", &sdk.ToolAnnotations{DestructiveHint: &yes})
	addNamed(s, "adds", &sdk.ToolAnnotations{DestructiveHint: &no})
	addNamed(s, "titled", &sdk.ToolAnnotations{Title: "Titled", OpenWorldHint: &yes})
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}})
	got := map[string]string{}
	for _, tool := range ownerTools(t, m, "x").Tools {
		got[tool.Name] = tool.Effect
	}
	if want := map[string]string{"silent": "", "reads": "reads", "deletes": "changes", "adds": "changes", "titled": ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("effects %v", got)
	}
}

// onList runs f while the server answers tools/list, once armed.
func onList(s *sdk.Server, f func(*sdk.ListToolsResult)) (arm func()) {
	var armed atomic.Bool
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, r sdk.Request) (sdk.Result, error) {
			result, e := next(ctx, method, r)
			if method == "tools/list" && e == nil && armed.CompareAndSwap(true, false) {
				f(result.(*sdk.ListToolsResult))
			}
			return result, e
		}
	})
	return func() { armed.Store(true) }
}

// The owner points a connection at another service. Nothing meant for the one
// reaches the other: no call, no list of tools, no switch.
func TestReplacedConnection(t *testing.T) {
	s, url := groupServer(t, "a", "b")
	var calls atomic.Int32
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, r sdk.Request) (sdk.Result, error) {
			if method == "tools/call" {
				calls.Add(1)
			}
			return next(ctx, method, r)
		}
	})
	_, other := groupServer(t, "a", "b")
	m, home := newManager(t)
	at := func(url string) { writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}}) }
	arm := onList(s, func(*sdk.ListToolsResult) { at(other) })
	ctx := context.Background()

	at(url)
	seen := Switch{Connection: "x", Tool: "a", Revision: ownerTools(t, m, "x").Revision}
	server := Switch{Connection: "x", Revision: connectionRevision(t, m, "x")}
	arm()
	_, e := m.CallTool(ctx, "x", "a", nil)
	kind(t, e, "McpConnectionError")
	if calls.Load() != 0 {
		t.Fatal("the call went to the server that was replaced")
	}
	_ = ownerTools(t, m, "x")
	kind(t, m.Switch(seen), "McpConflict")
	kind(t, m.Switch(server), "McpConflict")

	// A call that waits behind another one does not follow the connection either.
	at(url)
	first, _, e := m.state(ctx, "x")
	if e != nil {
		t.Fatal(e)
	}
	waiting := make(chan error, 1)
	go func() { _, e := m.CallTool(ctx, "x", "a", nil); waiting <- e }()
	time.Sleep(50 * time.Millisecond)
	at(other)
	release(first)
	kind(t, <-waiting, "McpConnectionError")

	at(url)
	arm()
	_, e = m.OwnerTools(ctx, "x")
	kind(t, e, "McpConnectionError")
	at(url)
	arm()
	_, e = m.ListTools(ctx, "x")
	kind(t, e, "McpConnectionError")
}

func TestListingLeavesOutWhatIsSwitchedOffMeanwhile(t *testing.T) {
	s, url := groupServer(t, "a", "b")
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url}})
	revision := ownerTools(t, m, "x").Revision
	arm := onList(s, func(*sdk.ListToolsResult) {
		if e := m.Switch(Switch{Connection: "x", Tool: "a", Revision: revision}); e != nil {
			t.Error(e)
		}
	})
	arm()
	_, e := m.DescribeTool(context.Background(), "x", "a")
	kind(t, e, "KeyError")
}

func TestToolNameWithACredentialIsNotListed(t *testing.T) {
	_, url := groupServer(t, "ok", "private-marker.write")
	m, home := newManager(t)
	if e := m.SaveCredential("x", Credential{Headers: map[string]string{"X-Key": "private-marker"}}); e != nil {
		t.Fatal(e)
	}
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url, CredentialRef: "x"}})
	inventory := ownerTools(t, m, "x")
	if inventory.states() != "+ok" {
		t.Fatalf("tools %q", inventory.states())
	}
	if e := m.Switch(Switch{Connection: "x", Tool: "ok", Revision: inventory.Revision}); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "mcp.json")); strings.Contains(string(b), "private-marker") {
		t.Fatalf("credential in %s", b)
	}
}

// A tool that the server describes wrongly makes a listing fail when it is on.
// It cannot be turned on, so the owner cannot lose the list that way.
func TestBrokenToolStaysOff(t *testing.T) {
	s, url := groupServer(t, "g.good", "g.broken")
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, r sdk.Request) (sdk.Result, error) {
			if method == "tools/list" {
				return &sdk.ListToolsResult{Tools: []*sdk.Tool{{Name: "g.good", InputSchema: map[string]any{"type": "object"}}, {Name: "g.broken"}}}, nil
			}
			return next(ctx, method, r)
		}
	})
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url, DisabledTools: []string{"*"}}})
	w := Switch{Connection: "x", Tool: "g.broken", On: true, Revision: ownerTools(t, m, "x").Revision}
	kind(t, m.Switch(w), "McpDiscoveryError")
	w.Tool, w.Group = "", "g"
	if e := m.Switch(w); e != nil {
		t.Fatal(e)
	}
	if got := ownerTools(t, m, "x").states(); got != "+g.good -g.broken" {
		t.Fatalf("tools %q", got)
	}
}

func TestGroupOffHoldsForAToolThatIsAway(t *testing.T) {
	s, url := groupServer(t, "g.a", "g.b", "h.a")
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: url, EnabledTools: []string{"g.a", "g.b", "h.a"}}})
	s.RemoveTools("g.b", "h.a")
	if e := m.Switch(Switch{Connection: "x", Group: "g", Revision: ownerTools(t, m, "x").Revision}); e != nil {
		t.Fatal(e)
	}
	addNamed(s, "g.b", nil)
	addNamed(s, "h.a", nil)
	if got := ownerTools(t, m, "x").states(); got != "+h.a -g.a -g.b" {
		t.Fatalf("tools %q", got)
	}
}

func TestNoSwitchAfterClose(t *testing.T) {
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"x": {Transport: "http", URL: "http://127.0.0.1:1/mcp"}})
	w := Switch{Connection: "x", Revision: connectionRevision(t, m, "x")}
	_ = m.Close()
	kind(t, m.Switch(w), "McpUnavailable")
	if b, _ := os.ReadFile(filepath.Join(home, "mcp.json")); strings.Contains(string(b), "disabled") {
		t.Fatalf("written: %s", b)
	}
}

// The current choice decides: a call that waited while the server was off and on
// again meets a switch that is on, and the server was not restarted.
func TestServerOffAndOnBeforeTheCallEnds(t *testing.T) {
	m, home := newManager(t)
	writeConfig(t, home, map[string]ServerConfig{"fixture": stdioFixture(t)})
	started, end := filepath.Join(home, "started"), filepath.Join(home, "end")
	results := make(chan any, 2)
	call := func() {
		v, e := m.CallTool(context.Background(), "fixture", "wait", map[string]any{"started": started, "end": end})
		if e != nil {
			results <- e
			return
		}
		results <- v.(map[string]any)["pid"]
	}
	go call()
	waitFor(t, "running call", func() bool { _, e := os.Stat(started); return e == nil })
	go call()
	time.Sleep(50 * time.Millisecond) // it waits for the running one
	for _, on := range []bool{false, true} {
		if e := m.Switch(Switch{Connection: "fixture", On: on, Revision: connectionRevision(t, m, "fixture")}); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(end, nil, 0600); e != nil {
		t.Fatal(e)
	}
	if first, second := <-results, <-results; first != second || first == nil {
		t.Fatalf("calls ended with %v and %v", first, second)
	}
}
