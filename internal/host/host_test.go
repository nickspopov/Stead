package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// scripted answers by the last user text; "block:*" waits for release.
type scripted struct {
	mu      sync.Mutex
	release chan struct{}
	started chan string
	answer  func(provider.Request) (provider.Result, error)
}

func lastUser(r provider.Request) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			return r.Messages[i].Text
		}
	}
	return ""
}

func (p *scripted) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	text := lastUser(r)
	if p.started != nil {
		select {
		case p.started <- text:
		default:
		}
	}
	p.mu.Lock()
	release := p.release
	p.mu.Unlock()
	if strings.HasPrefix(text, "block:") {
		select {
		case <-release:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	if p.answer != nil {
		return p.answer(r)
	}
	return provider.Result{Text: "answer to " + text}, nil
}

type fakeSlack struct {
	off   atomic.Bool // the Slack transport is down: deliveries fail and are retried
	mu    sync.Mutex
	sent  []string
	files []string
	stops []string
}

func (f *fakeSlack) deliver(_ context.Context, conversation, text, _ string) error {
	if f.off.Load() {
		return host.ErrTransportDisabled
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, conversation+": "+text)
	return nil
}
func (f *fakeSlack) file(_ context.Context, conversation, path, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, conversation+": "+path)
	return nil
}
func (f *fakeSlack) stop(conversation string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, conversation)
	return nil
}
func (f *fakeSlack) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent) + len(f.files)
}

type fixture struct {
	h     *host.Host
	e     *engine.Engine
	slack *fakeSlack
	home  string
}

func newFixture(t *testing.T, p provider.Client, python string) *fixture {
	t.Helper()
	home := t.TempDir()
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	config := engine.Config{Provider: "test", Model: "fast"}
	if python != "" {
		script, err := filepath.Abs("../../python/stead_repl.py")
		if err != nil {
			t.Fatal(err)
		}
		config.Python, config.KernelScript = python, script
	}
	e := &engine.Engine{Store: db, Provider: p, Config: config,
		ResolveModel:  func(context.Context, string) (string, string, error) { return "test", "fast", nil },
		ValidateModel: func(context.Context, string, string, string) error { return nil }}
	if err = e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	f := &fixture{e: e, slack: &fakeSlack{}, home: home}
	h := &host.Host{Home: home, ArtifactDir: filepath.Join(home, "artifacts"), Engine: e, Store: db,
		SlackDeliver: f.slack.deliver, SlackFile: f.slack.file, SlackStop: f.slack.stop}
	f.h = h
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(home, "tasks.sqlite"), Engine: e, ResidentEpoch: e.ResidentEpochAt, PollInterval: 5 * time.Millisecond,
		ResolveDestination: h.ResolveDestination, Deliver: h.Deliver, RootPeers: e.RootSessionPeers, ListRootPeers: e.ListRootSessionPeers,
		DeleteConversation: e.DeleteAgentConversation})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks, h.Tasks = service, service
	e.SendFile = h.SendFile
	e.SlackThread = h.SlackThread
	e.Config.ArtifactDirectory = h.ArtifactDir
	daemon, cancel := context.WithCancel(context.Background())
	if err = service.Start(daemon); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.Stop(context.Background())
		service.Close()
		e.Close()
		h.Close()
		db.Close()
	})
	return f
}

// slackRoute creates the real Slack ledger schema and binds one conversation.
func (f *fixture) slackRoute(t *testing.T, conversation string) {
	t.Helper()
	path := filepath.Join(f.home, "slack.sqlite")
	s, err := slack.New(slack.Config{BotToken: "xoxb-test", AppToken: "xapp-test", OwnerUserID: "U1", WorkspaceID: "T1", DBPath: path}, f.e)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO routes(id,conversation,channel,thread) VALUES('r1',?,'D1','1.0')`, conversation); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) create(t *testing.T, request, name string) string {
	t.Helper()
	r, err := f.h.CreateLocalConversation(context.Background(), host.CreateRequest{RequestID: request, Name: name, CWD: f.home})
	if err != nil {
		t.Fatal(err)
	}
	return r.ConversationID
}

func waitWork(t *testing.T, h *host.Host, request string, want ...string) host.Receipt {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := h.Receipt(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range want {
			if r.WorkStatus == status {
				return r
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("work %s status %q, want %v (%s)", request, r.WorkStatus, want, r.Detail)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOriginAndDestination(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create-local", "local")
	slackConversation, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.h.Tasks.Spawn(ctx, local, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Without slack.sqlite every root is local.
	if origin, err := f.h.Origin(ctx, slackConversation); err != nil || origin != host.OriginLocal {
		t.Fatalf("origin before Slack ledger %q %v", origin, err)
	}
	f.slackRoute(t, slackConversation)
	for conversation, want := range map[string][2]string{
		local: {host.OriginLocal, ""}, legacy: {host.OriginLocal, ""}, child.ID: {host.OriginChild, ""},
		slackConversation: {host.OriginSlack, slackConversation},
	} {
		origin, err := f.h.Origin(ctx, conversation)
		if err != nil || origin != want[0] {
			t.Fatalf("origin %s = %q %v, want %s", conversation, origin, err, want[0])
		}
		destination, err := f.h.ResolveDestination(ctx, conversation)
		if err != nil || destination != want[1] {
			t.Fatalf("destination %s = %q %v, want %q", conversation, destination, err, want[1])
		}
	}
	if _, err = f.h.Origin(ctx, "missing"); !errors.Is(err, host.ErrNotFound) {
		t.Fatalf("missing origin %v", err)
	}
}

func TestClosingClientNeverCancelsAcceptedLocalWork(t *testing.T) {
	p := &scripted{release: make(chan struct{}), started: make(chan string, 4)}
	f := newFixture(t, p, "")
	conversation := f.create(t, "create", "work")
	client, closeClient := context.WithCancel(context.Background())
	r, err := f.h.SendInput(client, host.InputRequest{RequestID: "in-1", ConversationID: conversation, Text: "block: long task", Mode: host.ModeFollowUp})
	if err != nil || r.Status != host.ReceiptAccepted || r.WorkID == "" {
		t.Fatalf("admission %+v %v", r, err)
	}
	select {
	case <-p.started:
	case <-time.After(10 * time.Second):
		t.Fatal("work never started")
	}
	closeClient()
	time.Sleep(50 * time.Millisecond)
	if run, status, err := f.e.Store.LatestRun(context.Background(), conversation); err != nil || status != "running" {
		t.Fatalf("closing the client affected the run %s %s %v", run, status, err)
	}
	close(p.release)
	done := waitWork(t, f.h, "in-1", "completed", "failed")
	if done.WorkStatus != "completed" {
		t.Fatalf("work %+v", done)
	}
	history, err := f.e.Store.Messages(context.Background(), conversation)
	if err != nil || len(history) != 2 || history[1].Text != "answer to block: long task" {
		t.Fatalf("history %+v %v", history, err)
	}
	if f.slack.count() != 0 {
		t.Fatalf("local output reached Slack: %+v", f.slack.sent)
	}
}

func TestLocalOutputNeverRoutesToSlack(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create", "local")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	// A child of a local root completes; its notice wakes the root, whose answer
	// stays in local history.
	if _, err = f.h.Tasks.Spawn(ctx, local, "worker", "child task"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		history, err := f.e.Store.Messages(ctx, local)
		if err != nil {
			t.Fatal(err)
		}
		if len(history) == 2 && strings.Contains(history[1].Text, "Subagent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("parent never processed the child notice: %+v", history)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Destinations snapshotted before the resolver (legacy jobs use the
	// conversation ID) are still not handed to Slack.
	if err = f.h.Deliver(ctx, tasks.Delivery{ID: "w1", ConversationID: local, Destination: local, Text: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if f.slack.count() != 0 {
		t.Fatalf("local output reached Slack: %+v", f.slack.sent)
	}
	if err = f.h.Deliver(ctx, tasks.Delivery{ID: "w2", ConversationID: routed, Destination: routed, Text: "slack"}); err != nil || f.slack.count() != 1 {
		t.Fatalf("Slack delivery %v %+v", err, f.slack.sent)
	}
	f.h.SlackDeliver = nil
	if err = f.h.Deliver(ctx, tasks.Delivery{ID: "w3", ConversationID: routed, Destination: routed, Text: "later"}); !errors.Is(err, host.ErrTransportDisabled) {
		t.Fatalf("disabled Slack delivery must stay pending: %v", err)
	}
}

func TestLocalSendFileRegistersArtifactNotSlack(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create", "files")
	if err := os.MkdirAll(f.h.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.h.ArtifactDir, "report.txt")
	if err := os.WriteFile(staged, []byte("report"), 0600); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.h.SendFile(ctx, local, staged, "Report")
	if err != nil || receipt == nil || receipt.Bytes != 6 {
		t.Fatalf("local receipt %+v %v", receipt, err)
	}
	if err := os.WriteFile(staged, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(f.home, "secret.txt")
	os.WriteFile(outside, []byte("x"), 0600)
	if _, err := f.h.SendFile(ctx, local, outside, "no"); err == nil {
		t.Fatal("file outside the artifact directory accepted")
	}
	list, err := f.h.LocalArtifacts(ctx, local)
	if err != nil || len(list) != 1 || list[0].Title != "Report" || list[0].Path != receipt.Path || list[0].SHA256 != receipt.SHA256 {
		t.Fatalf("artifacts %+v %v", list, err)
	}
	if data, err := os.ReadFile(list[0].Path); err != nil || string(data) != "report" {
		t.Fatalf("artifact copy %q %v", data, err)
	}
	if f.slack.count() != 0 {
		t.Fatalf("local file reached Slack: %+v", f.slack.files)
	}
}

func TestReceiptsDeduplicateAndConflict(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	first, err := f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "c1", Name: "one", CWD: f.home})
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "c1", Name: "one", CWD: f.home})
	if err != nil || !again.Duplicate || again.ConversationID != first.ConversationID {
		t.Fatalf("create retry %+v %v", again, err)
	}
	if _, err = f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "c1", Name: "two", CWD: f.home}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("create conflict %v", err)
	}
	if _, err = f.h.CreateLocalConversation(ctx, host.CreateRequest{RequestID: "c2", Name: "one", CWD: f.home}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("duplicate name %v", err)
	}
	conversation := first.ConversationID
	in, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "hello"})
	if err != nil || in.Mode != host.ModeFollowUp {
		t.Fatal(in, err)
	}
	retry, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "hello"})
	if err != nil || !retry.Duplicate || retry.WorkID != in.WorkID {
		t.Fatalf("input retry %+v %v", retry, err)
	}
	for _, changed := range []host.InputRequest{
		{RequestID: "i1", ConversationID: conversation, Text: "other"},
		{RequestID: "i1", ConversationID: conversation, Text: "hello", Mode: host.ModeSteer},
		{RequestID: "c1", ConversationID: conversation, Text: "hello"},
	} {
		if _, err = f.h.SendInput(ctx, changed); !errors.Is(err, host.ErrConflict) {
			t.Fatalf("input conflict %+v: %v", changed, err)
		}
	}
	waitWork(t, f.h, "i1", "completed")
	history, err := f.e.Store.Messages(ctx, conversation)
	if err != nil || len(history) != 2 {
		t.Fatalf("retry executed twice: %+v %v", history, err)
	}
	for _, bad := range []host.InputRequest{
		{RequestID: "", ConversationID: conversation, Text: "x"},
		{RequestID: "bad id", ConversationID: conversation, Text: "x"},
		{RequestID: "i2", ConversationID: conversation, Text: "  "},
		{RequestID: "i2a", ConversationID: conversation, Text: ""},
		{RequestID: "i2b", ConversationID: conversation, Text: "", AttachmentIDs: []string{"missing"}, Mode: host.ModeSteer},
		{RequestID: "i3", ConversationID: conversation, Text: "x", Mode: "now"},
		{RequestID: "i4", ConversationID: conversation, Text: strings.Repeat("x", host.MaxInputBytes+1)},
	} {
		if _, err = f.h.SendInput(ctx, bad); !errors.Is(err, host.ErrInvalid) {
			t.Fatalf("invalid input %q accepted: %v", bad.RequestID, err)
		}
	}
	if _, err = f.h.Receipt(ctx, "unknown"); !errors.Is(err, host.ErrNotFound) {
		t.Fatalf("unknown receipt %v", err)
	}
}

func TestInterruptedCreateRecoversByAllocatedID(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	pending := func(request, name, id string) host.CreateRequest {
		req := host.CreateRequest{RequestID: request, Name: name, CWD: f.home}
		r := host.Receipt{RequestID: request, CommandID: "x", Type: host.CommandCreate, ConversationID: id, Status: host.ReceiptPending, Name: name, Digest: host.CreateDigest(req), CreatedAt: time.Now().UTC()}
		raw, _ := json.Marshal(r)
		if err := f.e.Store.PutState(ctx, "host/v1/request/"+request, raw); err != nil {
			t.Fatal(err)
		}
		return req
	}
	// Crash after the catalog commit: the retry settles to exactly that root.
	committed := "0123456789abcdef0123456789abcdef"
	req := pending("c1", "committed", committed)
	if _, err := f.e.Sessions.Create(ctx, sessions.CreateOptions{ID: committed, Name: "committed", CWD: f.home}); err != nil {
		t.Fatal(err)
	}
	if r, err := f.h.Receipt(ctx, "c1"); err != nil || r.Status != host.ReceiptSettled || r.ConversationID != committed {
		t.Fatalf("receipt lookup must resolve the committed root: %+v %v", r, err)
	}
	if r, err := f.h.CreateLocalConversation(ctx, req); err != nil || r.ConversationID != committed || !r.Duplicate {
		t.Fatalf("retry %+v %v", r, err)
	}
	// Crash before the catalog commit: the retry creates the allocated ID once.
	fresh := "fedcba9876543210fedcba9876543210"
	req = pending("c2", "fresh", fresh)
	if r, err := f.h.Receipt(ctx, "c2"); err != nil || r.Status != host.ReceiptPending {
		t.Fatalf("uncommitted create must stay pending (retry same id): %+v %v", r, err)
	}
	if r, err := f.h.CreateLocalConversation(ctx, req); err != nil || r.ConversationID != fresh || r.Status != host.ReceiptSettled {
		t.Fatalf("recreate %+v %v", r, err)
	}
	// An unrelated root with the same name is never adopted.
	if _, err := f.e.Sessions.Create(ctx, sessions.CreateOptions{Name: "taken", CWD: f.home}); err != nil {
		t.Fatal(err)
	}
	req = pending("c3", "taken", "00000000000000000000000000000003")
	if _, err := f.h.CreateLocalConversation(ctx, req); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("same-name root adopted or created: %v", err)
	}
	if r, err := f.h.Receipt(ctx, "c3"); err != nil || r.Status != host.ReceiptRejected || r.ConversationID == "" {
		t.Fatalf("rejected receipt %+v %v", r, err)
	}
	list, err := f.e.Sessions.List(ctx, false)
	if err != nil || len(list) != 3 {
		t.Fatalf("sessions %+v %v", list, err)
	}
}

func TestInterruptedInputAdmissionResolvesWithoutDuplicate(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "faults")
	pending := func(request, text string) {
		r := host.Receipt{RequestID: request, Type: host.CommandInput, ConversationID: conversation, Status: host.ReceiptPending, Mode: host.ModeFollowUp, Digest: host.InputDigest(conversation, host.ModeFollowUp, text), CreatedAt: time.Now().UTC()}
		raw, _ := json.Marshal(r)
		if err := f.e.Store.PutState(ctx, "host/v1/request/"+request, raw); err != nil {
			t.Fatal(err)
		}
	}
	// Fault after the task row commit, before the accepted receipt.
	pending("i1", "first")
	admitted, err := f.h.Tasks.EnqueueWithMode(ctx, conversation, "local:i1", "first", host.ModeFollowUp, store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := f.h.Receipt(ctx, "i1"); err != nil || r.Status != host.ReceiptAccepted || r.WorkID != admitted.ID {
		t.Fatalf("lost-ACK lookup %+v %v", r, err)
	}
	if r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "first"}); err != nil || !r.Duplicate || r.WorkID != admitted.ID {
		t.Fatalf("same-payload retry %+v %v", r, err)
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "changed"}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("different-payload retry %v", err)
	}
	waitWork(t, f.h, "i1", "completed")
	// Fault after the pending receipt, before the task row.
	pending("i2", "second")
	if r, err := f.h.Receipt(ctx, "i2"); err != nil || r.Status != host.ReceiptPending {
		t.Fatalf("unadmitted input must stay pending, not 404: %+v %v", r, err)
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "other"}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("different-payload retry of pending %v", err)
	}
	r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "second"})
	if err != nil || r.Status != host.ReceiptAccepted {
		t.Fatalf("same-payload retry of pending %+v %v", r, err)
	}
	waitWork(t, f.h, "i2", "completed")
	again, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "second"})
	if err != nil || !again.Duplicate || again.WorkID != r.WorkID {
		t.Fatalf("retry after acceptance %+v %v", again, err)
	}
	history, err := f.e.Store.Messages(ctx, conversation)
	if err != nil || len(history) != 4 {
		t.Fatalf("each input must run exactly once: %+v %v", history, err)
	}
	// A client disconnect after validation does not abandon a bound request.
	client, closeClient := context.WithCancel(ctx)
	closeClient()
	if _, err = f.h.SendInput(client, host.InputRequest{RequestID: "i3", ConversationID: conversation, Text: "third"}); err == nil {
		waitWork(t, f.h, "i3", "completed")
	} else if r, lookupErr := f.h.Receipt(ctx, "i3"); lookupErr == nil && r.Status == host.ReceiptAccepted {
		t.Fatalf("admitted input reported as failed: %v", err)
	}
}

type recorder struct {
	mu     sync.Mutex
	events []engine.Event
}

func (r *recorder) Observe(e engine.Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func TestCommandsInvalidateSnapshots(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	events := &recorder{}
	f.e.Observer = events
	conversation := f.create(t, "create", "events")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	invalidations := 0
	for _, e := range events.events {
		if e.Kind == host.EventSnapshotInvalidate && e.ConversationID == conversation {
			invalidations++
		}
	}
	if invalidations < 2 {
		t.Fatalf("create and input must invalidate snapshots: %+v", events.events)
	}
}

// A local client writes into a Slack-routed root; its answers stay local while
// queued non-local work in the same root still reaches Slack.
func TestSlackConversationsAreWritableLocally(t *testing.T) {
	ctx := context.Background()
	p := &scripted{answer: func(r provider.Request) (provider.Result, error) {
		if text := lastUser(r); !strings.HasPrefix(text, "fail:") {
			return provider.Result{Text: "answer to " + text}, nil
		}
		return provider.Result{}, errors.New("provider down")
	}}
	f := newFixture(t, p, "")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: routed, Text: "hi"}); err != nil {
		t.Fatalf("local input into a Slack conversation: %v", err)
	}
	waitWork(t, f.h, "i1", "completed")
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: routed, Text: "fail: boom"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i2", "failed")
	history, err := f.e.Store.Messages(ctx, routed)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) < 2 || history[1].Text != "answer to hi" {
		t.Fatalf("local answer must be in history: %+v", history)
	}
	// A queued agent message into the same root keeps its Slack delivery.
	if _, err = f.h.Tasks.Enqueue(ctx, routed, "session-create:"+routed, "from peer", store.Source{Kind: "agent", Name: "peer"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.slack.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("non-local work never reached Slack")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tasksDB, err := sql.Open("sqlite", filepath.Join(f.home, "tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer tasksDB.Close()
	var local, delivered int
	if err = tasksDB.QueryRow(`SELECT COUNT(CASE WHEN dedup_key LIKE 'local:%' AND destination='' AND delivery_status='' THEN 1 END),COUNT(CASE WHEN delivery_status<>'' THEN 1 END) FROM work WHERE conversation_id=?`, routed).Scan(&local, &delivered); err != nil {
		t.Fatal(err)
	}
	f.slack.mu.Lock()
	sent := append([]string(nil), f.slack.sent...)
	f.slack.mu.Unlock()
	if local != 2 || delivered != 1 || len(sent) != 1 || !strings.HasPrefix(sent[0], routed+": answer to ") {
		t.Fatalf("local rows %d, delivered rows %d, Slack %q", local, delivered, sent)
	}
	if _, err = f.h.SetModel(ctx, host.ModelRequest{RequestID: "m1", ConversationID: routed, Provider: "test", Model: "fast"}); err != nil {
		t.Fatalf("Slack model %v", err)
	}
	if _, err = f.h.Stop(ctx, host.StopRequest{RequestID: "s0", ConversationID: routed, ExpectedRunID: "run"}); !errors.Is(err, host.ErrUnsupported) || len(f.slack.stops) != 0 {
		t.Fatalf("Slack stop cannot be run-fenced: %v %v", err, f.slack.stops)
	}
	r, err := f.h.Stop(ctx, host.StopRequest{RequestID: "s1", ConversationID: routed})
	if err != nil || len(f.slack.stops) != 1 || r.Status != host.ReceiptSettled {
		t.Fatalf("Slack stop must use the Slack transport: %+v %v %v", r, err, f.slack.stops)
	}
}

func TestStopIsFencedByExpectedRun(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 4)}
	f := newFixture(t, p, "")
	conversation := f.create(t, "create", "stop")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "block: first"}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	run, status, err := f.e.Store.LatestRun(ctx, conversation)
	if err != nil || status != "running" {
		t.Fatal(run, status, err)
	}
	_, err = f.h.Stop(ctx, host.StopRequest{RequestID: "s1", ConversationID: conversation, ExpectedRunID: "older"})
	var stale *host.StaleRunError
	if !errors.As(err, &stale) || !errors.Is(err, host.ErrStaleRun) || stale.CurrentRunID != run || stale.CurrentStatus != "running" {
		t.Fatalf("stale stop %v", err)
	}
	if _, status, _ = f.e.Store.LatestRun(ctx, conversation); status != "running" {
		t.Fatalf("stale stop had side effects: %s", status)
	}
	r, err := f.h.Stop(ctx, host.StopRequest{RequestID: "s2", ConversationID: conversation, ExpectedRunID: run})
	if err != nil || r.RunID != run || len(r.Scope) != len(host.StopScope) {
		t.Fatalf("stop %+v %v", r, err)
	}
	waitWork(t, f.h, "i1", "cancelled", "failed")
	if _, status, _ = f.e.Store.LatestRun(ctx, conversation); status != "cancelled" {
		t.Fatalf("run status %s", status)
	}
	if retry, err := f.h.Stop(ctx, host.StopRequest{RequestID: "s2", ConversationID: conversation, ExpectedRunID: run}); err != nil || !retry.Duplicate {
		t.Fatalf("stop retry %+v %v", retry, err)
	}
	// The stopped run is now stale; a later run is never stopped by it.
	close(p.release)
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "next"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i2", "completed")
	if _, err = f.h.Stop(ctx, host.StopRequest{RequestID: "s3", ConversationID: conversation, ExpectedRunID: run}); !errors.Is(err, host.ErrStaleRun) {
		t.Fatalf("stop of a finished run %v", err)
	}
	child, err := f.h.Tasks.Spawn(ctx, conversation, "worker", "child")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.h.Stop(ctx, host.StopRequest{RequestID: "s4", ConversationID: child.ID}); !errors.Is(err, host.ErrUnsupported) {
		t.Fatalf("child stop %v", err)
	}
}

func TestSteerIsAbsorbedByActiveRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 8)}
	steered := make(chan bool, 1)
	p.answer = func(r provider.Request) (provider.Result, error) {
		for _, m := range r.Messages {
			if m.Role == "user" && m.Text == "also this" {
				select {
				case steered <- true:
				default:
				}
				return provider.Result{Text: "both done"}, nil
			}
		}
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: json.RawMessage(`{"code":"print(1)"}`)}}}, nil
	}
	f := newFixture(t, p, python)
	conversation := f.create(t, "create", "steer")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "block: start"}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "also this", Mode: host.ModeSteer}); err != nil {
		t.Fatal(err)
	}
	close(p.release)
	first := waitWork(t, f.h, "i1", "completed", "failed")
	second := waitWork(t, f.h, "i2", "completed", "failed")
	if first.WorkStatus != "completed" || second.WorkStatus != "completed" || len(steered) != 1 {
		t.Fatalf("steer %+v %+v steered=%d", first, second, len(steered))
	}
	runs, err := f.e.Store.RecentRuns(ctx, conversation, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("steered input must join the active run, runs %+v %v", runs, err)
	}
}

func TestKernelStateNeverStartsKernel(t *testing.T) {
	f := newFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "kernel")
	if state := f.e.KernelState(conversation); state.State != "absent" {
		t.Fatalf("kernel state %+v", state)
	}
}

// Stop(expected A) racing with A finishing and queued B being claimed: B is
// either run to completion (stop was stale) or cancelled while still queued;
// a run of B is never cancelled.
func TestStopRaceNeverCancelsSuccessorRun(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 64)}
	f := newFixture(t, p, "")
	for i := 0; i < 25; i++ {
		p.mu.Lock()
		p.release = make(chan struct{})
		release := p.release
		p.mu.Unlock()
		conversation := f.create(t, fmt.Sprintf("create-%d", i), fmt.Sprintf("race %d", i))
		a, b := fmt.Sprintf("a-%d", i), fmt.Sprintf("b-%d", i)
		if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: a, ConversationID: conversation, Text: "block: A"}); err != nil {
			t.Fatal(err)
		}
		for text := <-p.started; text != "block: A"; text = <-p.started {
		}
		runA, _, err := f.e.Store.LatestRun(ctx, conversation)
		if err != nil {
			t.Fatal(err)
		}
		queued, err := f.h.SendInput(ctx, host.InputRequest{RequestID: b, ConversationID: conversation, Text: "B"})
		if err != nil {
			t.Fatal(err)
		}
		var stopErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); close(release) }()
		go func() {
			defer wg.Done()
			_, stopErr = f.h.Stop(ctx, host.StopRequest{RequestID: fmt.Sprintf("s-%d", i), ConversationID: conversation, ExpectedRunID: runA})
		}()
		wg.Wait()
		if stopErr != nil && !errors.Is(stopErr, host.ErrStaleRun) {
			t.Fatal(stopErr)
		}
		final := waitWork(t, f.h, b, "completed", "cancelled", "failed")
		status, _, err := f.e.InputReceipt(ctx, "task:"+queued.WorkID)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case final.WorkStatus == "completed" && status == "completed":
		case final.WorkStatus == "cancelled" && status == "unknown" && stopErr == nil:
		default:
			t.Fatalf("iteration %d: B work %s, B run %s, stop %v", i, final.WorkStatus, status, stopErr)
		}
	}
}

// failFinalReceipt injects a store fault: the receipt for request can no longer
// reach status, as if the daemon died between admission and its final write.
func (f *fixture) failFinalReceipt(t *testing.T, request, status string) func() {
	t.Helper()
	// Same busy_timeout as the production store, which may still be writing.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.home, "state.sqlite")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	name := "fault_" + strings.ReplaceAll(request, "-", "_")
	stmt := fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON state WHEN NEW.key='host/v1/request/%s' AND json_extract(NEW.value,'$.status')='%s' BEGIN SELECT RAISE(ABORT,'injected fault'); END`, name, request, status)
	if _, err = db.Exec(stmt); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := db.Exec("DROP TRIGGER " + name); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

func storedStatus(t *testing.T, f *fixture, request string) string {
	t.Helper()
	raw, err := f.e.Store.GetState(context.Background(), "host/v1/request/"+request)
	if err != nil {
		t.Fatal(err)
	}
	var r host.Receipt
	if err = json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r.Status
}

func TestRetryAfterRejectionIsResolvableAfterFinalWriteFault(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "rejected retry")
	// An earlier attempt was definitively rejected.
	rejected := host.Receipt{RequestID: "i9", Type: host.CommandInput, ConversationID: conversation, Status: host.ReceiptRejected, Detail: "earlier failure", Mode: host.ModeFollowUp, Digest: host.InputDigest(conversation, host.ModeFollowUp, "retry me"), CreatedAt: time.Now().UTC()}
	raw, _ := json.Marshal(rejected)
	if err := f.e.Store.PutState(ctx, "host/v1/request/i9", raw); err != nil {
		t.Fatal(err)
	}
	if r, err := f.h.Receipt(ctx, "i9"); err != nil || r.Status != host.ReceiptRejected {
		t.Fatalf("rejected receipt %+v %v", r, err)
	}
	// The retry succeeds, but its final receipt write is lost.
	restore := f.failFinalReceipt(t, "i9", host.ReceiptAccepted)
	r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i9", ConversationID: conversation, Text: "retry me"})
	if err != nil || r.Status != host.ReceiptAccepted || r.WorkID == "" {
		t.Fatalf("retry %+v %v", r, err)
	}
	if status := storedStatus(t, f, "i9"); status != host.ReceiptPending {
		t.Fatalf("durable receipt before the final write must be pending, got %s", status)
	}
	got, err := f.h.Receipt(ctx, "i9")
	if err != nil || got.Status != host.ReceiptAccepted || got.WorkID != r.WorkID {
		t.Fatalf("GET after the fault must report the admitted work: %+v %v", got, err)
	}
	// The fault connection is a second writer that the store does not expect.
	// Drop the trigger only after the run stopped writing.
	waitWork(t, f.h, "i9", "completed")
	restore()
	if got, err := f.h.Receipt(ctx, "i9"); err != nil || got.Status != host.ReceiptAccepted {
		t.Fatalf("GET after restore %+v %v", got, err)
	}
	if status := storedStatus(t, f, "i9"); status != host.ReceiptAccepted {
		t.Fatalf("GET must repair the receipt, got %s", status)
	}
	history, err := f.e.Store.Messages(ctx, conversation)
	if err != nil || len(history) != 2 {
		t.Fatalf("input must run exactly once: %+v %v", history, err)
	}

	// The same for create: rejected, retried, final write lost, GET settles.
	req := host.CreateRequest{RequestID: "c9", Name: "created on retry", CWD: f.home}
	id := "abcdefabcdefabcdefabcdefabcdef12"
	rejectedCreate := host.Receipt{RequestID: "c9", CommandID: "x", Type: host.CommandCreate, ConversationID: id, Status: host.ReceiptRejected, Name: req.Name, Digest: host.CreateDigest(req), CreatedAt: time.Now().UTC()}
	raw, _ = json.Marshal(rejectedCreate)
	if err = f.e.Store.PutState(ctx, "host/v1/request/c9", raw); err != nil {
		t.Fatal(err)
	}
	restore = f.failFinalReceipt(t, "c9", host.ReceiptSettled)
	created, err := f.h.CreateLocalConversation(ctx, req)
	if err != nil || created.ConversationID != id {
		t.Fatalf("create retry %+v %v", created, err)
	}
	if status := storedStatus(t, f, "c9"); status != host.ReceiptPending {
		t.Fatalf("durable create receipt must be pending, got %s", status)
	}
	if got, err := f.h.Receipt(ctx, "c9"); err != nil || got.Status != host.ReceiptSettled || got.ConversationID != id {
		t.Fatalf("GET after create fault %+v %v", got, err)
	}
	restore()
}

func TestDefaultModelSetAppliesLive(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	f.e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		p, m, _ := strings.Cut(selector, "/")
		return p, m, nil
	}
	var saved []string
	f.e.PersistDefault = func(p, m, thinking string) error {
		saved = append(saved, p+"/"+m+":"+thinking)
		return nil
	}
	plain, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	managed := f.create(t, "create", "own selection")
	done := make(chan struct{})
	go func() { // runs read the default concurrently
		defer close(done)
		for i := 0; i < 100; i++ {
			if _, _, _, err := f.e.ConversationModel(ctx, plain); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	r, err := f.h.SetModel(ctx, host.ModelRequest{RequestID: "d1", Model: "other/big", Thinking: "high"})
	<-done
	if err != nil || r.Status != host.ReceiptSettled || r.ConversationID != "" {
		t.Fatalf("default set %+v %v", r, err)
	}
	model := func(id string) string {
		p, m, thinking, err := f.e.ConversationModel(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p + "/" + m + ":" + thinking
	}
	created := f.create(t, "create2", "after the change")
	if model(plain) != "other/big:high" || model(managed) != "test/fast:" || model(created) != "other/big:high" {
		t.Fatalf("plain %s managed %s created %s", model(plain), model(managed), model(created))
	}
	if len(saved) != 1 || saved[0] != "other/big:high" {
		t.Fatalf("persisted %v", saved)
	}
	f.e.PersistDefault = func(string, string, string) error { return errors.New("disk full") }
	if _, err = f.h.SetModel(ctx, host.ModelRequest{RequestID: "d2", Model: "third/small"}); err == nil {
		t.Fatal("unsaved default accepted")
	}
	if p, m, thinking := f.e.DefaultModel(); p+"/"+m+":"+thinking != "other/big:high" {
		t.Fatalf("failed save changed the default: %s/%s:%s", p, m, thinking)
	}
}

// A live default change during a run leaves the rest of that run (runtime.info,
// context, inference) on its starting model; the next run uses the new one.
func TestDefaultModelChangeWaitsForTheNextRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	p := &scripted{}
	f := newFixture(t, p, python)
	f.e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		m, n, _ := strings.Cut(selector, "/")
		return m, n, nil
	}
	var mu sync.Mutex
	var seen []string
	p.answer = func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		last := r.Messages[len(r.Messages)-1]
		seen = append(seen, r.Model+" "+last.Role+" "+strings.TrimSpace(last.Text))
		if last.Role == "user" && last.Text == "first" {
			if err := f.e.SetDefaultModel(ctx, "", "other/big", ""); err != nil {
				return provider.Result{}, err
			}
			return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: json.RawMessage(`{"code":"import stead\nprint(stead.call('runtime.info')['model'])"}`)}}}, nil
		}
		return provider.Result{Text: "done"}, nil
	}
	plain, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"first", "second"} {
		request := fmt.Sprintf("i%d", i)
		if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: request, ConversationID: plain, Text: text}); err != nil {
			t.Fatal(err)
		}
		if r := waitWork(t, f.h, request, "completed", "failed"); r.WorkStatus != "completed" {
			t.Fatalf("%s %+v", text, r)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen[0] != "fast user first" || !strings.HasPrefix(seen[1], "fast tool") || !strings.Contains(seen[1], "fast") || strings.Contains(seen[1], "big") || seen[2] != "big user second" {
		t.Fatalf("requests %q", seen)
	}
}

// Unrelated commits during a subtree stop of a finished task make every
// observation inconclusive; the stop must then change nothing.
func TestSubtreeStopOfASettledTaskNeverActsOnAnInconclusiveObservation(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "finished")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i1", "completed")
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; ; n++ {
			select {
			case <-done:
				return
			default:
			}
			if err := f.e.Store.PutState(ctx, "test/noise", []byte(strconv.Itoa(n))); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	r, err := f.h.Stop(ctx, host.StopRequest{RequestID: "s1", ConversationID: conversation, Subtree: true})
	close(done)
	wg.Wait()
	if err != nil && !errors.Is(err, host.ErrChanging) || err == nil && len(r.Scope) != 0 {
		t.Fatalf("stop of a finished task under unrelated writes: %+v %v", r, err)
	}
	if raw, err := f.e.Store.GetState(ctx, "host/v1/stopped/"+conversation); err != nil || raw != nil {
		t.Fatalf("stop record written: %s %v", raw, err)
	}
	s, err := f.h.Settlement(ctx, conversation)
	if err != nil || len(s.Reasons) != 0 || s.Stopped {
		t.Fatalf("finished task changed: %+v %v", s, err)
	}
	if r, err = f.h.Stop(ctx, host.StopRequest{RequestID: "s2", ConversationID: conversation, Subtree: true}); err != nil || len(r.Scope) != 0 {
		t.Fatalf("quiet stop of a finished task: %+v %v", r, err)
	}
}
