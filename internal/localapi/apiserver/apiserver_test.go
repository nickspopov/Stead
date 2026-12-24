package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// pythonProvider answers a user turn with one python_repl cell and the cell
// result with a final text, like a real model doing one calculation.
type pythonProvider struct{ calls atomic.Int64 }

func (p *pythonProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	n := p.calls.Add(1)
	last := r.Messages[len(r.Messages)-1]
	if last.Role == "tool" {
		return provider.Result{Text: "done: 42"}, nil
	}
	args, _ := json.Marshal(map[string]string{"code": "value = 6 * 7\nprint(value)"})
	return provider.Result{ToolCalls: []provider.ToolCall{{ID: fmt.Sprintf("cell-%d", n), Name: "python_repl", Arguments: args}}}, nil
}

type daemon struct {
	home   string
	socket string
	host   *host.Host
	hub    *engine.Hub
	api    http.Handler
	client *localclient.Client
}

// startDaemon composes a real engine, task scheduler, process service, memory
// and host in a temporary home, and serves the API on the owner socket.
func startDaemon(t *testing.T) *daemon {
	return startDaemonWithProvider(t, &pythonProvider{})
}

func startDaemonWithProvider(t *testing.T, model provider.Client) *daemon {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithCancel(context.Background())
	home := t.TempDir()
	var closers []func()
	t.Cleanup(func() {
		cancel()
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	})
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { db.Close() })
	mem, err := memory.Open(filepath.Join(home, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Memory: mem, Provider: model,
		ResolveModel: func(_ context.Context, selector string) (string, string, error) {
			p, m, _ := strings.Cut(selector, "/")
			return p, m, nil
		},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Models: []provider.Model{{Provider: "codex", ID: "gpt-5.5", Name: "GPT-5.5", ContextWindow: 400000, Input: []string{"text"}, Reasoning: true},
			{Provider: provider.ClaudeCLIProvider, ID: "opus", Name: "Claude Opus", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true}},
		Config: engine.Config{BoardHome: home, Python: python, KernelScript: script, Provider: "test", Model: "fake", Thinking: "low"}}
	hub := engine.NewHub()
	runtime.Observer = hub
	closers = append(closers, func() { runtime.Close() })
	if err = runtime.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	h := &host.Host{Home: home, ArtifactDir: filepath.Join(home, "artifacts"), Engine: runtime, Store: db, Memory: mem}
	closers = append(closers, func() { h.Close() })
	scheduler, err := tasks.Open(tasks.Config{Path: filepath.Join(home, "tasks.sqlite"), Workers: 2, Engine: runtime, ResidentEpoch: runtime.ResidentEpochAt, PollInterval: 10 * time.Millisecond,
		ResolveDestination: h.ResolveDestination, Deliver: h.Deliver, RootPeers: runtime.RootSessionPeers, ListRootPeers: runtime.ListRootSessionPeers, DeleteConversation: runtime.DeleteAgentConversation, ChildStopped: h.ChildStopped})
	if err != nil {
		t.Fatal(err)
	}
	runtime.Tasks, h.Tasks = scheduler, scheduler
	closers = append(closers, func() { scheduler.Close() })
	procs, err := processes.Open(processes.Config{Root: filepath.Join(home, "processes"), Notify: runtime.NotifyProcess})
	if err != nil {
		t.Fatal(err)
	}
	runtime.Processes, h.Processes = procs, procs
	closers = append(closers, func() { procs.Close() })
	api, err := NewHandler(Config{Host: h, Hub: hub, Instance: "test1", State: func() string { return "running" }})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { owner.Close() })
	if err = owner.StartControl(ctx, service.Controls{API: api, ConnContext: localapi.ConnContext}); err != nil {
		t.Fatal(err)
	}
	if err = scheduler.Start(ctx); err != nil {
		t.Fatal(err)
	}
	closers = append(closers, func() { scheduler.Stop(context.Background()) })
	client, err := localclient.New(home)
	if err != nil {
		t.Fatal(err)
	}
	closers = append(closers, client.Close)
	socket, _ := service.SocketPath(home)
	return &daemon{home: home, socket: socket, host: h, hub: hub, api: api, client: client.Profile(localapi.DefaultProfile)}
}

func apiCode(err error) string {
	var apiErr *localclient.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// collect reads updates until a run.finished event for conv, failing on timeout.
func collect(t *testing.T, updates <-chan localclient.Update, conv string) []localapi.Event {
	t.Helper()
	var events []localapi.Event
	timeout := time.After(20 * time.Second)
	for {
		select {
		case u, ok := <-updates:
			if !ok {
				t.Fatal("subscription closed")
			}
			if u.Event == nil {
				continue
			}
			events = append(events, *u.Event)
			if u.Event.Kind == localapi.EventRunFinished && u.Event.ConversationID == conv {
				return events
			}
		case <-timeout:
			t.Fatalf("no run.finished; got %+v", events)
		}
	}
}

func awaitConnected(t *testing.T, updates <-chan localclient.Update) {
	t.Helper()
	select {
	case u := <-updates:
		if u.State != localclient.StateConnected {
			t.Fatalf("first update = %+v", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not connected")
	}
}

type delayedProvider struct {
	calls   atomic.Int64
	release chan struct{}
}

func (p *delayedProvider) Complete(ctx context.Context, _ provider.Request) (provider.Result, error) {
	if p.calls.Add(1) > 1 {
		return provider.Result{Text: "recovered"}, nil
	}
	provider.ReportModelWait(ctx, true)
	defer provider.ReportModelWait(ctx, false)
	select {
	case <-ctx.Done():
		return provider.Result{}, ctx.Err()
	case <-p.release:
		return provider.Result{}, provider.ErrFirstOutputTimeout
	}
}

func TestDelayedModelCanBeSeenOnReconnectAndReleasesQueue(t *testing.T) {
	p := &delayedProvider{release: make(chan struct{}, 1)}
	d := startDaemonWithProvider(t, p)
	defer close(p.release)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := d.client
	created, err := c.CreateConversation(ctx, "create", localapi.CreateConversationPayload{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.ConversationID
	updates := c.Subscribe(ctx, id)
	awaitConnected(t, updates)
	submit := func(key string) {
		t.Helper()
		if _, err := c.Submit(ctx, key, id, key, localapi.ModeFollowUp); err != nil {
			t.Fatal(err)
		}
	}
	submit("first")
	for u := range updates {
		if u.Event != nil && u.Event.Kind == localapi.EventSnapshotInvalidate && strings.Contains(string(u.Event.Payload), "conversations") {
			snap, err := c.Snapshot(ctx, id, 10)
			if err != nil {
				t.Fatal(err)
			}
			if snap.Conversation.LastRun != nil && snap.Conversation.LastRun.ModelDelayed {
				break
			}
		}
	}
	submit("second")
	p.release <- struct{}{}
	for _, status := range []string{"failed", "completed"} {
		events := collect(t, updates, id)
		var end localapi.RunPayload
		if err := json.Unmarshal(events[len(events)-1].Payload, &end); err != nil || end.Status != status || d.host.Engine.ModelDelayed(end.RunID) {
			t.Fatalf("expected %s and no delay, got %+v: %v", status, end, err)
		}
		if status == "failed" {
			if end.Failure != store.FailureModelTimeout || !strings.Contains(end.FailedModel, "/") {
				t.Fatalf("the event does not name the failure: %+v", end)
			}
			details, err := c.RunEvents(ctx, id, end.RunID)
			if err != nil || !slices.ContainsFunc(details.Events, func(event localapi.RunEvent) bool {
				return event.Kind == "host" && event.Detail == store.FailurePrefix+store.FailureModelTimeout
			}) {
				t.Fatalf("missing timeout failure: %+v %v", details, err)
			}
			snap, err := c.Snapshot(ctx, id, 10)
			if err != nil || !slices.ContainsFunc(snap.Runs, func(run localapi.RunState) bool {
				return run.ID == end.RunID && run.Failure == store.FailureModelTimeout && strings.Contains(run.FailedModel, "/")
			}) {
				t.Fatalf("snapshot runs do not name the failure: %+v %v", snap.Runs, err)
			}
		}
	}
	if p.calls.Load() != 2 {
		t.Fatalf("got %d calls", p.calls.Load())
	}
}

func TestLocalAPIRunsPythonTurnAndStreamsEventsToTwoClients(t *testing.T) {
	d := startDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := d.client

	info, err := c.Info(ctx)
	if err != nil || info.DaemonInstance != "test1" || info.MemoryRevision == "" || info.Limits.MaxPageRows != 50 || info.State != "running" {
		t.Fatalf("info=%+v err=%v", info, err)
	}

	created, err := c.CreateConversation(ctx, "create-1", localapi.CreateConversationPayload{Name: "inbox"})
	if err != nil || created.Status != localapi.ReceiptSettled || created.ConversationID == "" {
		t.Fatalf("create=%+v err=%v", created, err)
	}
	conv := created.ConversationID
	again, err := c.CreateConversation(ctx, "create-1", localapi.CreateConversationPayload{Name: "inbox"})
	if err != nil || !again.Duplicate || again.ConversationID != conv {
		t.Fatalf("retry=%+v err=%v", again, err)
	}
	if _, err = c.CreateConversation(ctx, "create-1", localapi.CreateConversationPayload{Name: "other"}); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("reused request id err=%v", err)
	}

	all := c.Subscribe(ctx, "")
	second, err := localclient.New(d.home)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	scoped := second.Subscribe(ctx, conv)
	awaitConnected(t, all)
	awaitConnected(t, scoped)

	accepted, err := c.Submit(ctx, "input-1", conv, "compute 👋", localapi.ModeFollowUp)
	if err != nil || accepted.Status != localapi.ReceiptAccepted || accepted.WorkID == "" {
		t.Fatalf("submit=%+v err=%v", accepted, err)
	}
	fromAll, fromScoped := collect(t, all, conv), collect(t, scoped, conv)
	var kinds []string
	var seqs []int64
	for _, e := range fromAll {
		if e.ConversationID == conv {
			kinds = append(kinds, e.Kind)
			seqs = append(seqs, e.Seq)
		}
	}
	if len(fromScoped) != len(seqs) {
		t.Fatalf("clients disagree: all=%v scoped=%+v", seqs, fromScoped)
	}
	for i, e := range fromScoped {
		if e.Seq != seqs[i] || e.Cursor != fmt.Sprintf("test1:%d", e.Seq) || e.ProfileID != localapi.DefaultProfile {
			t.Fatalf("event %d = %+v, want seq %d", i, e, seqs[i])
		}
	}
	joined := strings.Join(kinds, " ")
	for _, want := range []string{"run.started", "tool.started", "tool.finished", "message.appended", "run.finished"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s in %s", want, joined)
		}
	}
	for _, e := range fromScoped {
		if e.Kind == localapi.EventToolFinished {
			var p localapi.ToolPayload
			if err = json.Unmarshal(e.Payload, &p); err != nil || p.Status != "ok" || p.CallID == "" || p.DurationMS == nil {
				t.Fatalf("tool.finished payload=%s err=%v", e.Payload, err)
			}
		}
	}

	snapshot, err := c.Snapshot(ctx, conv, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(snapshot.Version, "test1:") || snapshot.Conversation.Origin != localapi.OriginLocal || !snapshot.Conversation.Writable || snapshot.Conversation.Name != "inbox" || snapshot.Conversation.Active {
		t.Fatalf("snapshot header = %+v", snapshot)
	}
	if len(snapshot.Rows) != 3 {
		t.Fatalf("rows = %+v", snapshot.Rows)
	}
	user, step, answer := snapshot.Rows[0], snapshot.Rows[1].Step, snapshot.Rows[2]
	if user.Kind != localapi.RowUser || user.Text.Text != "compute 👋" || step == nil || step.Status != localapi.StepOK || !strings.Contains(step.Code.Text, "6 * 7") ||
		step.Stdout == nil || step.Stdout.Text != "42\n" || step.ResultMessageID == 0 || answer.Text.Text != "done: 42" {
		t.Fatalf("rows = %+v step=%+v", snapshot.Rows, step)
	}
	older, err := c.History(ctx, conv, snapshot.Rows[1].ID, 50)
	if err != nil || len(older.Rows) != 1 || older.Rows[0].ID != user.ID || older.HasMore {
		t.Fatalf("history=%+v err=%v", older, err)
	}

	receipt, err := c.Receipt(ctx, "input-1")
	if err != nil || receipt.WorkID != accepted.WorkID || receipt.WorkStatus == "" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	kernel, err := c.Kernel(ctx, conv)
	found := false
	for _, v := range kernel.Variables {
		found = found || v.Name == "value" && v.Type == "number" && v.Bytes == 2
	}
	if err != nil || !kernel.HasCheckpoint || !found {
		t.Fatalf("kernel=%+v err=%v", kernel, err)
	}
	timings, err := c.Timings(ctx, conv, 5)
	if err != nil || len(timings.Runs) != 1 || timings.Runs[0].ToolCalls != 1 || timings.Runs[0].ModelCalls != 2 || timings.Runs[0].WallNS <= 0 {
		t.Fatalf("timings=%+v err=%v", timings, err)
	}
	events, err := c.RunEvents(ctx, conv, timings.Runs[0].RunID)
	if err != nil || len(events.Events) == 0 {
		t.Fatalf("run events=%+v err=%v", events, err)
	}
	model, err := c.Model(ctx, conv)
	if err != nil || model.Effective.Model != "fake" || model.Applies != "next_run" {
		t.Fatalf("model=%+v err=%v", model, err)
	}
	if _, err = c.Stop(ctx, "stop-1", conv, timings.Runs[0].RunID); apiCode(err) != localapi.CodeStaleTarget {
		t.Fatalf("stale stop err=%v", err)
	}
	work, err := c.Work(ctx, conv)
	if err != nil || work.RootID != conv || len(work.Agents) != 0 {
		t.Fatalf("work=%+v err=%v", work, err)
	}
	shells, err := c.Shells(ctx, conv)
	if err != nil || len(shells.Shells) != 0 {
		t.Fatalf("shells=%+v err=%v", shells, err)
	}
	if _, err = c.ShellTail(ctx, conv, "missing", 10); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("missing shell err=%v", err)
	}
	tree, err := c.MemoryTree(ctx, "", "")
	if err != nil || tree.Revision != info.MemoryRevision {
		t.Fatalf("memory tree=%+v err=%v", tree, err)
	}
	if _, err = c.MemoryFile(ctx, tree.Revision, "missing.md"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("missing memory err=%v", err)
	}
	list, err := c.Conversations(ctx, "", 10, "")
	if err != nil || len(list.Conversations) != 1 || list.Conversations[0].ID != conv || list.Conversations[0].LastRun == nil || list.Conversations[0].LastRun.Status != "completed" {
		t.Fatalf("conversations=%+v err=%v", list, err)
	}
}

// rawEvents opens an SSE stream without the client's reconnect loop.
func rawEvents(t *testing.T, socket, query string) *bufio.Reader {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET /v1/events%s HTTP/1.1\r\nHost: stead\r\n\r\n", query)
	return bufio.NewReader(conn)
}

func nextEvent(t *testing.T, reader *bufio.Reader) localapi.Event {
	t.Helper()
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v", err)
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			var event localapi.Event
			if err = json.Unmarshal([]byte(data), &event); err != nil {
				t.Fatal(err)
			}
			return event
		}
	}
}

func resyncReason(t *testing.T, event localapi.Event) string {
	t.Helper()
	var p localapi.ResyncPayload
	if event.Kind != localapi.EventResync || json.Unmarshal(event.Payload, &p) != nil {
		t.Fatalf("event = %+v, want resync", event)
	}
	return p.Reason
}

func TestEventsResyncOnUnknownCursorAndSlowReader(t *testing.T) {
	d := startDaemon(t)
	if reason := resyncReason(t, nextEvent(t, rawEvents(t, d.socket, "?after=other:3"))); reason != "restart" {
		t.Fatalf("other instance reason = %s", reason)
	}
	if reason := resyncReason(t, nextEvent(t, rawEvents(t, d.socket, "?after=test1:999999"))); reason != "gap" {
		t.Fatalf("future cursor reason = %s", reason)
	}

	// Replay closes the snapshot/subscribe race: a cursor inside the window
	// receives exactly the later events.
	d.hub.Observe(engine.Event{Kind: engine.EventShellChanged, ConversationID: "x", ShellID: "s1", Status: "running"})
	cursor := fmt.Sprintf("test1:%d", d.hub.Seq())
	d.hub.Observe(engine.Event{Kind: engine.EventShellChanged, ConversationID: "x", ShellID: "s2", Status: "exited"})
	replayed := nextEvent(t, rawEvents(t, d.socket, "?after="+cursor))
	var shell localapi.ShellPayload
	if json.Unmarshal(replayed.Payload, &shell) != nil || shell.ShellID != "s2" || replayed.Seq != int64(d.hub.Seq()) || replayed.ProfileID != localapi.DefaultProfile {
		t.Fatalf("replayed = %+v", replayed)
	}

	slow := rawEvents(t, d.socket, "")
	time.Sleep(100 * time.Millisecond) // let the handler subscribe
	started := time.Now()
	for i := 0; i < 20000; i++ {
		d.hub.Observe(engine.Event{Kind: engine.EventShellChanged, ConversationID: "x", ShellID: strings.Repeat("s", 200), Status: "running"})
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("publishing to a stalled reader blocked the runtime for %v", elapsed)
	}
	for {
		event := nextEvent(t, slow)
		if event.Kind == localapi.EventResync {
			if reason := resyncReason(t, event); reason != "slow_reader" {
				t.Fatalf("slow reader reason = %s", reason)
			}
			break
		}
	}
}

// raw sends one request on the owner socket and returns status and body.
func raw(t *testing.T, d *daemon, method, path, body string, headers ...string) (int, []byte) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", d.socket)
	}}
	defer transport.CloseIdleConnections()
	request, _ := http.NewRequest(method, "http://stead"+path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func post(t *testing.T, d *daemon, body string, headers ...string) (int, localapi.Error) {
	t.Helper()
	status, data := raw(t, d, http.MethodPost, "/v1/profiles/default/commands", body, headers...)
	var apiErr localapi.Error
	json.Unmarshal(data, &apiErr)
	return status, apiErr
}

// Profile-scoped routes answer only for the default profile; there are no
// unscoped compatibility routes.
func TestProfileScopedRoutes(t *testing.T) {
	d := startDaemon(t)
	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/v1/profiles/default/conversations", 200, ""},
		{"/v1/profiles/other/conversations", 404, localapi.CodeNotFound},
		{"/v1/profiles/other/commands/r1", 404, localapi.CodeNotFound},
		{"/v1/conversations", 404, localapi.CodeNotFound},
		{"/v1/jobs", 404, localapi.CodeNotFound},
	}
	for _, c := range cases {
		status, data := raw(t, d, http.MethodGet, c.path, "")
		var body localapi.Error
		json.Unmarshal(data, &body)
		if status != c.status || body.Code != c.code {
			t.Errorf("%s: status=%d body=%s", c.path, status, data)
		}
	}
	if status, data := raw(t, d, http.MethodPost, "/v1/profiles/other/commands", `{}`); status != 404 || !strings.Contains(string(data), localapi.CodeNotFound) {
		t.Errorf("POST other profile: status=%d body=%s", status, data)
	}

	ctx := context.Background()
	profiles, err := d.client.Profiles(ctx)
	if err != nil || !reflect.DeepEqual(profiles.Profiles, []localapi.Profile{{ID: "default", Name: "Stead", Mode: localapi.ModeHarness, State: "running", Model: "test/fake"}}) {
		t.Fatalf("profiles=%+v err=%v", profiles, err)
	}
	if err = os.WriteFile(filepath.Join(d.home, "config.json"), []byte(`{"name":"Nova","model":"x"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if profiles, err = d.client.Profiles(ctx); err != nil || len(profiles.Profiles) != 1 || profiles.Profiles[0].Name != "Nova" {
		t.Fatalf("named profiles=%+v err=%v", profiles, err)
	}
	info, err := d.client.Info(ctx)
	if err != nil || info.ProtocolVersion != 2 {
		t.Fatalf("info=%+v err=%v", info, err)
	}

	stream := rawEvents(t, d.socket, "")
	time.Sleep(100 * time.Millisecond) // let the handler subscribe
	d.hub.Observe(engine.Event{Kind: engine.EventShellChanged, ConversationID: "x", ShellID: "s1", Status: "running"})
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			if !strings.Contains(line, `"profile_id":"default"`) {
				t.Fatalf("frame without profile_id: %s", line)
			}
			break
		}
	}
}

// The catalog is the daemon's pinned engine.Models; thinking levels are sent
// only where the daemon knows them.
func TestModelCatalogListsPinnedModels(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	info, err := d.client.Info(ctx)
	if err != nil || !slices.Contains(info.Capabilities, "models") {
		t.Fatalf("info=%+v err=%v", info, err)
	}
	catalog, err := d.client.Models(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []localapi.CatalogModel{
		{Provider: "codex", ID: "gpt-5.5", Name: "GPT-5.5", ContextWindow: 400000, Input: []string{"text"}, Reasoning: true},
		{Provider: "claude-cli", ID: "opus", Name: "Claude Opus", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true, ThinkingLevels: []string{"low", "medium", "high", "xhigh", "max"}},
	}
	if !reflect.DeepEqual(catalog.Models, want) {
		t.Fatalf("models = %+v", catalog.Models)
	}
}

func TestModelSetDefaultChangesHomeDefault(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	info, err := d.client.Info(ctx)
	if err != nil || !slices.Contains(info.Capabilities, localapi.CommandModelSetDefault) {
		t.Fatalf("capabilities %v err %v", info.Capabilities, err)
	}
	r, err := d.client.SetDefaultModel(ctx, "default-model", "", "codex/gpt-5.5", "high")
	if err != nil || r.Status != localapi.ReceiptSettled || r.ConversationID != "" {
		t.Fatalf("receipt %+v err %v", r, err)
	}
	if info, err = d.client.Info(ctx); err != nil || info.DefaultModel != (localapi.ModelSelection{Provider: "codex", Model: "gpt-5.5", Thinking: "high"}) {
		t.Fatalf("default %+v err %v", info.DefaultModel, err)
	}
	// model.set stays conversation-scoped: no conversation_id is still rejected.
	if _, err = d.client.SetModel(ctx, "no-conversation", "", "", "codex/other", ""); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("model.set without conversation err %v", err)
	}
	created, err := d.client.CreateConversation(ctx, "create", localapi.CreateConversationPayload{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.client.Command(ctx, localapi.Command{RequestID: "scoped-default", Type: localapi.CommandModelSetDefault, ConversationID: created.ConversationID, Payload: []byte(`{"provider":"","model":"codex/other"}`)}); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("model.set_default with conversation err %v", err)
	}
	if _, err = d.client.SetDefaultModel(ctx, "default-empty", "", "", ""); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("empty model err %v", err)
	}
	if info, err = d.client.Info(ctx); err != nil || info.DefaultModel.Model != "gpt-5.5" {
		t.Fatalf("rejected commands changed the default: %+v %v", info.DefaultModel, err)
	}
}

func TestContextSizes(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if got, err := d.client.ContextSizes(ctx, true); err != nil || got.Models == nil || len(got.Models) != 0 {
		t.Fatalf("without sizes: %+v %v", got, err)
	}
	published, failure := map[string]int(nil), errors.New("offline")
	d.host.Engine.ContextSizes = provider.NewContextSizes(nil, nil, d.host.Engine.Models, func(context.Context) (map[string]int, error) { return published, failure })
	d.host.Engine.PersistContextSize = func(string, int) error { return nil }
	// Offline the catalog still answers and a maximum is refused with the reason.
	want := localapi.ContextSizes{Models: []localapi.ContextSize{{Provider: "codex", Model: "gpt-5.5", Current: 400000, Standard: 400000}}}
	if got, err := d.client.ContextSizes(ctx, true); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("offline: %+v %v", got, err)
	}
	if _, err := d.client.SetContextSize(ctx, "codex", "gpt-5.5", "maximum"); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("offline maximum err %v", err)
	}
	published, failure = map[string]int{"codex/gpt-5.5": 872000}, nil
	want.Models[0].Maximum = 872000
	if got, err := d.client.ContextSizes(ctx, true); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	want.Models[0].Current = 872000
	if got, err := d.client.SetContextSize(ctx, "codex", "gpt-5.5", "maximum"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	// Known sizes come without a lookup; the daemon-wide catalog keeps the standard ones.
	published, failure = nil, errors.New("offline")
	if got, err := d.client.ContextSizes(ctx, false); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if catalog, err := d.client.Models(ctx); err != nil || catalog.Models[0].ContextWindow != 400000 {
		t.Fatalf("catalog %+v %v", catalog, err)
	}
	for _, c := range []localapi.ContextSizeChoice{{Provider: "codex", Model: "missing", Size: "standard"}, {Provider: "claude-cli", Model: "opus", Size: "standard"}, {Provider: "codex", Model: "gpt-5.5", Size: "872000"}} {
		if _, err := d.client.SetContextSize(ctx, c.Provider, c.Model, c.Size); apiCode(err) != localapi.CodeInvalidRequest {
			t.Fatalf("%+v err %v", c, err)
		}
	}
}

func TestCreateConversationKeepsWorkingDirectory(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := d.client.CreateConversation(ctx, "create-cwd", localapi.CreateConversationPayload{Name: "stead", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.client.Snapshot(ctx, created.ConversationID, 1)
	if err != nil || snapshot.Conversation.CWD != dir {
		t.Fatalf("cwd = %q, want %q (err %v)", snapshot.Conversation.CWD, dir, err)
	}
	if _, err = d.client.CreateConversation(ctx, "create-rel", localapi.CreateConversationPayload{Name: "rel", CWD: "relative/dir"}); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative cwd err = %v", err)
	}
}

func TestRejectsOversizedUnsafeAndUnverifiedRequests(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	created, err := d.client.CreateConversation(ctx, "create-r", localapi.CreateConversationPayload{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	conv := created.ConversationID
	cases := []struct {
		name, body string
		headers    []string
		status     int
		code       string
	}{
		{"oversized body", `{"request_id":"a","type":"input.submit","conversation_id":"` + conv + `","payload":{"text":"` + strings.Repeat("x", 300<<10) + `","mode":"follow_up"}}`, nil, 413, localapi.CodeTooLarge},
		{"oversized input", `{"request_id":"b","type":"input.submit","conversation_id":"` + conv + `","payload":{"text":"` + strings.Repeat("x", 129<<10) + `","mode":"follow_up"}}`, nil, 413, localapi.CodeTooLarge},
		{"unknown field", `{"request_id":"c","type":"input.submit","conversation_id":"` + conv + `","payload":{"text":"hi","mode":"follow_up","admin":true}}`, nil, 400, localapi.CodeInvalidRequest},
		{"bad mode", `{"request_id":"d","type":"input.submit","conversation_id":"` + conv + `","payload":{"text":"hi","mode":"now"}}`, nil, 400, localapi.CodeInvalidRequest},
		{"stop without scope", `{"request_id":"e","type":"conversation.stop","conversation_id":"` + conv + `","payload":{"expected_run_id":"r"}}`, nil, 400, localapi.CodeInvalidRequest},
		{"unknown conversation", `{"request_id":"f","type":"input.submit","conversation_id":"nope","payload":{"text":"hi","mode":"follow_up"}}`, nil, 404, localapi.CodeNotFound},
		{"browser origin", `{}`, []string{"Origin", "http://evil.example"}, 403, localapi.CodeForbidden},
	}
	for _, c := range cases {
		status, body := post(t, d, c.body, c.headers...)
		if status != c.status || body.Code != c.code {
			t.Errorf("%s: status=%d body=%+v", c.name, status, body)
		}
	}
	// A server that forgot ConnContext fails closed.
	unverified := httptest.NewServer(d.api)
	defer unverified.Close()
	response, err := http.Get(unverified.URL + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("unverified peer status = %d", response.StatusCode)
	}
}
