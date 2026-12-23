package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// reflector answers the reflector child's model request; root turns answer "ok".
type reflectionFixture struct {
	t         *testing.T
	e         *Engine
	root      string
	memoryDir string
	statePath string
	mu        sync.Mutex
	reflector func(context.Context, provider.Request) (provider.Result, error)
	briefs    []string
}

func newReflectionFixture(t *testing.T) *reflectionFixture {
	t.Helper()
	f := &reflectionFixture{t: t, statePath: filepath.Join(t.TempDir(), "state.sqlite")}
	db, err := store.Open(f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	f.memoryDir = filepath.Join(t.TempDir(), "memory")
	mem, err := memory.Open(f.memoryDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Memory: mem, Config: Config{Provider: "fixture", Model: "default", System: "review"},
		ResolveModel: func(_ context.Context, selector string) (string, string, error) {
			if selector != "fixture/alternate" {
				return "", "", errors.New("unsupported model")
			}
			return "fixture", "alternate", nil
		},
		ValidateModel: func(_ context.Context, _, _, thinking string) error {
			if thinking == "unbounded" {
				return errors.New("unsupported thinking")
			}
			return nil
		},
	}
	e.Provider = reviewProvider(func(ctx context.Context, r provider.Request) (provider.Result, error) {
		if strings.Contains(r.Messages[0].Text, "You are the background reflector") {
			f.mu.Lock()
			f.briefs = append(f.briefs, r.Messages[0].Text)
			reflector := f.reflector
			f.mu.Unlock()
			return reflector(ctx, r)
		}
		if strings.HasPrefix(r.Messages[len(r.Messages)-1].Text, "[subagent-done ") {
			return provider.Result{}, nil
		}
		return provider.Result{Text: "ok"}, nil
	})
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, ResidentEpoch: e.ResidentEpochAt, Workers: 2, PollInterval: time.Millisecond, DeleteConversation: e.DeleteAgentConversation})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	if err = service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close(); _ = e.Close(); _ = db.Close() })
	f.e = e
	if f.root, err = e.StartConversation(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.setReflector(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nothing new\n" + reflectionNoop}, nil
	})
	return f
}

func (f *reflectionFixture) setReflector(fn func(context.Context, provider.Request) (provider.Result, error)) {
	f.mu.Lock()
	f.reflector = fn
	f.mu.Unlock()
}

func (f *reflectionFixture) turn(text string) {
	f.t.Helper()
	if _, err := f.e.Respond(context.Background(), f.root, text); err != nil {
		f.t.Fatal(err)
	}
}

var compactionClock int64

func (f *reflectionFixture) compacted() {
	f.t.Helper()
	if _, err := f.call(f.root, "reflection.settings", map[string]any{"trigger": "compaction-event"}); err != nil {
		f.t.Fatal(err)
	}
	compactionClock++
	raw := fmt.Sprintf(`{"status":"completed","completedNs":%d}`, compactionClock)
	if err := f.e.Store.PutState(context.Background(), "context:compaction:"+f.root, json.RawMessage(raw)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reflectionFixture) call(caller, method string, args any) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.e.capability(context.Background(), caller, method, raw)
}

func (f *reflectionFixture) cursor() reflectionCursor {
	f.t.Helper()
	cursor, _, err := f.e.reflectionCursor(context.Background(), f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	return cursor
}

func (f *reflectionFixture) run() (reflectionRun, bool) {
	f.t.Helper()
	run, active, err := f.e.activeReflection(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return run, active
}

func (f *reflectionFixture) children() []tasks.Agent {
	f.t.Helper()
	children, err := f.e.Tasks.Collect(context.Background(), f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	return children
}

func (f *reflectionFixture) revision() string {
	f.t.Helper()
	snapshot, err := f.e.Memory.Snapshot(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return snapshot.Revision
}

// settled waits until the run left "running" and the root is quiet.
func (f *reflectionFixture) settled(status string) {
	f.t.Helper()
	reviewWait(f.t, func() bool {
		_, active := f.run()
		return !active && f.cursor().LastStatus != "" && strings.HasPrefix(f.cursor().LastStatus, status)
	})
	f.quiet()
}

func (f *reflectionFixture) git(args ...string) string {
	f.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", f.memoryDir}, args...)...).CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// quiet waits until the root has no pending notice or running turn.
func (f *reflectionFixture) quiet() {
	f.t.Helper()
	ctx := context.Background()
	reviewWait(f.t, func() bool {
		unsettled, err := f.e.Tasks.HasUnsettledChildren(ctx, f.root)
		pending, err2 := f.e.Tasks.HasPendingInput(ctx, f.root)
		_, status, err3 := f.e.Store.LatestRun(ctx, f.root)
		return err == nil && err2 == nil && err3 == nil && !unsettled && !pending && status != "running" && !f.e.Tasks.IsWorkerConversation(f.root)
	})
}

// childrenDeleted waits until every reflector child is deleted and dequeued.
func (f *reflectionFixture) childrenDeleted() {
	f.t.Helper()
	reviewWait(f.t, func() bool {
		var cleanup []reflectionCleanup
		if err := f.e.readContinual(context.Background(), reflectionCleanupKey, &cleanup); err != nil || len(cleanup) != 0 {
			return false
		}
		for _, child := range f.children() {
			if child.Status != "deleted" {
				return false
			}
		}
		return true
	})
}

// notWoken checks that the root ran no turn after run and holds no child notice.
func (f *reflectionFixture) notWoken(run string) {
	f.t.Helper()
	ctx := context.Background()
	latest, _, err := f.e.Store.LatestRun(ctx, f.root)
	pending, err2 := f.e.Tasks.HasPendingInput(ctx, f.root)
	if err != nil || err2 != nil || latest != run || pending {
		f.t.Fatalf("root woken: run %q -> %q pending=%v %v %v", run, latest, pending, err, err2)
	}
	for after := int64(0); ; {
		page, more, err := f.e.Store.MessagesAfter(ctx, f.root, after, store.MaxViewPage, 1)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, m := range page {
			after = m.ID
			if m.Source != nil && m.Source.Kind == "subagent" {
				f.t.Fatalf("root received a child notice: %+v", m)
			}
		}
		if !more {
			return
		}
	}
}

func TestReflectionAutoCommitOnePerHomeAndCleanup(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	release := make(chan struct{})
	f.setReflector(func(ctx context.Context, r provider.Request) (provider.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
		readBeforeWrite(f.e, r.Conversation, "human.md")
		if _, err := f.e.capability(ctx, r.Conversation, "memory.write", json.RawMessage(`{"path":"human.md","content":"Owner drinks tea.","message":"reflection(test): tea"}`)); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{Text: "added tea\n" + reflectionCommitted}, nil
	})
	f.turn("first")
	seeded := f.cursor()
	if seeded.ThroughID == 0 {
		t.Fatal("first sight did not seed the cursor at the latest message")
	}
	f.turn("I drink tea")
	if len(f.children()) != 0 {
		t.Fatal("spawned without a compaction")
	}
	f.compacted()
	f.turn("third")
	run, active := f.run()
	if !active || run.Status != "running" || len(f.children()) != 1 {
		t.Fatalf("one child expected: %+v %v %d", run, active, len(f.children()))
	}
	f.compacted()
	f.turn("fourth while running")
	if len(f.children()) != 1 {
		t.Fatalf("second reflection admitted while one runs: %d", len(f.children()))
	}
	base := f.revision()
	rootRun, _, err := f.e.Store.LatestRun(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	f.settled("committed")
	if cursor := f.cursor(); cursor.ThroughID < run.ThroughID || cursor.LastRevision == base {
		t.Fatalf("cursor %+v run %+v", cursor, run)
	}
	f.mu.Lock()
	brief := f.briefs[0]
	f.mu.Unlock()
	if !strings.Contains(brief, `"text":"I drink tea"`) || !strings.Contains(brief, "Base revision: ") || strings.Contains(brief, "fourth while running") {
		t.Fatalf("brief slice %q", brief)
	}
	// The host settles the child and deletes it without a parent turn.
	f.childrenDeleted()
	f.notWoken(rootRun)
	// The compaction seen while busy stayed armed for the next root turn end.
	f.turn("fifth")
	reviewWait(t, func() bool {
		_, active := f.run()
		return !active && len(f.children()) == 2 && f.cursor().CompactionNS == compactionClock
	})
	f.childrenDeleted()
}

func TestReflectionNoopAdvancesWithoutCommit(t *testing.T) {
	f := newReflectionFixture(t)
	f.turn("first")
	f.turn("small talk")
	base := f.revision()
	f.compacted()
	f.turn("third")
	run, _ := f.run()
	f.settled("no-op")
	if cursor := f.cursor(); cursor.ThroughID != run.ThroughID || cursor.LastRevision != base || f.revision() != base {
		t.Fatalf("no-op cursor %+v base %s now %s", cursor, base, f.revision())
	}
}

func TestReflectionFailureKeepsCursorAndChildAndBacksOff(t *testing.T) {
	f := newReflectionFixture(t)
	f.setReflector(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("provider down")
	})
	f.turn("first")
	before := f.cursor()
	f.compacted()
	f.turn("second")
	rootRun, _, err := f.e.Store.LatestRun(context.Background(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.settled("failed")
	cursor := f.cursor()
	if cursor.ThroughID != before.ThroughID || cursor.RetryAfterRuns < reflectionBackoffRuns || cursor.LastStatus != "failed: child failed" {
		t.Fatalf("failure advanced, no backoff or wrong status: %+v", cursor)
	}
	f.notWoken(rootRun)
	f.setReflector(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "done, no final line"}, nil
	})
	f.compacted()
	for range 2 {
		f.turn("during backoff")
		if len(f.children()) != 1 {
			t.Fatalf("retried during backoff: %d children", len(f.children()))
		}
	}
	if f.children()[0].Status != "failed" {
		t.Fatalf("failed child not kept: %+v", f.children())
	}
	for len(f.children()) == 1 {
		runs, err := f.e.completedRunsAfter(context.Background(), f.root, cursor.ThroughID)
		if err != nil || runs > cursor.RetryAfterRuns {
			t.Fatalf("backoff never expired: runs=%d %v", runs, err)
		}
		f.turn("later")
	}
	f.settled("failed: report")
	children := f.children()
	if len(children) != 2 || children[0].Status == "deleted" || children[1].Status == "deleted" {
		t.Fatalf("contradictory report child deleted: %+v", children)
	}
	if f.cursor().ThroughID != before.ThroughID {
		t.Fatal("missing final line advanced the cursor")
	}
}

func TestReflectionSettingsRoundTripValidationAndChildRejection(t *testing.T) {
	f := newReflectionFixture(t)
	raw, err := f.call(f.root, "reflection.settings", map[string]any{})
	var view struct {
		Settings  ReflectionSettings `json:"settings"`
		ActiveRun *reflectionRun     `json:"active_run"`
	}
	if err != nil || json.Unmarshal(raw, &view) != nil || view.Settings != (ReflectionSettings{Trigger: "step-count", StepCount: 25, Thinking: "medium"}) || view.ActiveRun != nil {
		t.Fatalf("defaults %s %v", raw, err)
	}
	if _, err = f.call(f.root, "reflection.settings", map[string]any{"trigger": "step-count", "step_count": 2, "model": "fixture/alternate", "thinking": "high"}); err != nil {
		t.Fatal(err)
	}
	raw, _ = f.call(f.root, "reflection.settings", map[string]any{})
	want := ReflectionSettings{Trigger: "step-count", StepCount: 2, Model: "fixture/alternate", Thinking: "high"}
	if json.Unmarshal(raw, &view) != nil || view.Settings != want {
		t.Fatalf("round trip %s", raw)
	}
	for _, bad := range []map[string]any{{"trigger": "hourly"}, {"step_count": 0}, {"step_count": 501}, {"merge": "auto"}, {"model": "unknown/model"}, {"thinking": "unbounded"}, {"unknown": 1}} {
		if _, err = f.call(f.root, "reflection.settings", bad); err == nil {
			t.Fatalf("invalid settings accepted %v", bad)
		}
	}
	child, err := f.e.Tasks.Spawn(context.Background(), f.root, "plain", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"reflection.settings", "reflection.run"} {
		if _, err = f.call(child.ID, method, map[string]any{}); err == nil {
			t.Fatalf("%s accepted from a child", method)
		}
	}
	// step-count fires on the second completed turn after the cursor.
	f.quiet()
	page, _, err := f.e.Store.MessagePage(context.Background(), f.root, 0, 1, 1)
	if err != nil || len(page) == 0 {
		t.Fatalf("%v %+v", err, f.children())
	}
	if err = f.e.writeContinual(context.Background(), reflectionCursorKey+f.root, reflectionCursor{ThroughID: page[0].ID}); err != nil {
		t.Fatal(err)
	}
	f.turn("one")
	if _, active := f.run(); active {
		t.Fatal("fired before step_count runs")
	}
	f.turn("two")
	run, active := f.run()
	if !active {
		t.Fatal("step-count did not fire")
	}
	f.settled("no-op")
	if cursor := f.cursor(); cursor.ThroughID != run.ThroughID {
		t.Fatalf("cursor %+v", cursor)
	}
	if _, err = f.call(f.root, "reflection.settings", map[string]any{"trigger": "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.call(f.root, "reflection.run", map[string]any{}); err == nil {
		t.Fatal("reflection.run ran while off")
	}
}

func TestReflectionNeverTriggersForChildren(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	child, err := f.e.Tasks.Spawn(ctx, f.root, "worker", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	f.quiet()
	if err = f.e.Store.PutState(ctx, "context:compaction:"+child.ID, json.RawMessage(`{"status":"completed","completedNs":99}`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = f.e.reflectAtTurnEnd(ctx, child.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, seen, _ := f.e.reflectionCursor(ctx, child.ID); seen {
		t.Fatal("child conversation got a reflection cursor")
	}
	if _, active := f.run(); active {
		t.Fatal("child turn started a reflection")
	}
	// An ordinary child still wakes its parent.
	reviewWait(t, func() bool {
		page, _, err := f.e.Store.MessagesAfter(ctx, f.root, 0, store.MaxViewPage, 1)
		for _, m := range page {
			if err == nil && m.Source != nil && m.Source.Kind == "subagent" && m.Source.ID == child.ID {
				return true
			}
		}
		return false
	})
}

// The host drains a partial backlog only up to the history the chain started
// with; later messages wait for the trigger.
func TestReflectionDrainStopsAtHighWater(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	f.turn("first")
	release := make(chan struct{})
	f.setReflector(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
		select {
		case <-release:
			return provider.Result{Text: reflectionNoop}, nil
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	})
	big := strings.Repeat("x", 4000)
	appendN := func(n int) {
		for range n {
			if err := f.e.Store.Append(ctx, f.root, store.Message{Role: "user", Text: big}); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendN(70) // three slices
	rootRun, _, err := f.e.Store.LatestRun(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.call(f.root, "reflection.run", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var run reflectionRun
	if err = json.Unmarshal(raw, &run); err != nil || !run.Partial || run.HighWater <= run.ThroughID {
		t.Fatalf("first slice %s %v", raw, err)
	}
	appendN(70) // arrives while the chain runs
	close(release)
	reviewWait(t, func() bool { _, active := f.run(); return !active && !f.cursor().Partial })
	f.childrenDeleted()
	f.mu.Lock()
	runs := len(f.briefs)
	f.mu.Unlock()
	if cursor := f.cursor(); runs != 3 || cursor.ThroughID != run.HighWater {
		t.Fatalf("drain took %d runs to %d, want 3 runs to high water %d", runs, cursor.ThroughID, run.HighWater)
	}
	f.notWoken(rootRun)
}

// The Resident gets no cursor and no reflector under any trigger, while an
// ordinary root in the same home keeps reflecting.
func TestReflectionNeverTriggersForResident(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	resident, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, trigger := range []string{"step-count", "compaction-event", "off"} {
		if _, err = f.call(f.root, "reflection.settings", map[string]any{"trigger": trigger, "step_count": 1}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			for _, m := range []store.Message{{Role: "user", Text: "synthetic " + trigger}, {Role: "assistant", Text: "ok"}} {
				if err = f.e.Store.Append(ctx, resident, m); err != nil {
					t.Fatal(err)
				}
			}
			if err = f.e.reflectAtTurnEnd(ctx, resident); err != nil {
				t.Fatal(err)
			}
			compactionClock++
			raw := fmt.Sprintf(`{"status":"completed","completedNs":%d}`, compactionClock)
			if err = f.e.Store.PutState(ctx, "context:compaction:"+resident, json.RawMessage(raw)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, seen, _ := f.e.reflectionCursor(ctx, resident); seen {
		t.Fatal("resident got a reflection cursor")
	}
	if _, active := f.run(); active {
		t.Fatal("resident turn started a reflection")
	}
	if children, err := f.e.Tasks.Collect(ctx, resident); err != nil || len(children) != 0 {
		t.Fatalf("resident children %+v %v", children, err)
	}
	f.compacted()
	f.turn("first")
	f.compacted()
	f.turn("second")
	f.settled("no-op")
	if len(f.children()) != 1 {
		t.Fatalf("ordinary root reflector children: %+v", f.children())
	}
}

func TestResidentManualReflectionDoesNotAutoContinue(t *testing.T) {
	ctx := t.Context()
	f := newReflectionFixture(t)
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.root = id
	rows := make([]store.Message, 50)
	for i := range rows {
		rows[i] = store.Message{Role: "user", Text: strings.Repeat("x", 4096)}
	}
	if _, err = f.e.Store.AppendBatch(ctx, id, rows); err != nil {
		t.Fatal(err)
	}
	raw, err := f.call(id, "reflection.run", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var run reflectionRun
	if err = json.Unmarshal(raw, &run); err != nil || !run.Partial || run.HighWater <= run.ThroughID {
		t.Fatalf("expected multiple slices: %s %v", raw, err)
	}
	f.settled("no-op")
	f.childrenDeleted()
	// Clearing the active run and starting the next slice share reflectMu.
	// Wait for that entire decision, not just the transient empty slot.
	f.e.reflectMu.Lock()
	_, active := f.run()
	f.e.reflectMu.Unlock()
	if active {
		t.Fatal("automatic continuation started a second slice")
	}
	if got := f.cursor().ThroughID; got != run.ThroughID {
		t.Fatalf("automatic continuation advanced %d to %d", run.ThroughID, got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.briefs) != 1 {
		t.Fatalf("expected one manual slice, got %d", len(f.briefs))
	}
}

func TestReflectionSliceBoundPartialRearmAndSkipAhead(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	f.turn("first")
	seed := f.cursor()
	big := strings.Repeat("ω", 3000) // 6000 bytes, clipped to 4 KiB
	appendN := func(n int) {
		for range n {
			if err := f.e.Store.Append(ctx, f.root, store.Message{Role: "user", Text: big}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// drain waits until the host has drained the partial chain.
	drain := func(from int) []string {
		reviewWait(t, func() bool { _, active := f.run(); return !active && !f.cursor().Partial })
		f.quiet()
		f.mu.Lock()
		defer f.mu.Unlock()
		return append([]string(nil), f.briefs[from:]...)
	}
	appendN(70) // about 290 KiB: three slices
	rootRun, _, err := f.e.Store.LatestRun(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.call(f.root, "reflection.run", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var run reflectionRun
	if err = json.Unmarshal(raw, &run); err != nil || !run.Partial || run.SkippedTo != 0 || run.ThroughID <= seed.ThroughID {
		t.Fatalf("first slice %s %v", raw, err)
	}
	briefs := drain(0)
	if len(briefs) != 3 {
		t.Fatalf("partial backlog took %d runs, want 3", len(briefs))
	}
	f.notWoken(rootRun)
	for _, brief := range briefs {
		transcript := brief[strings.Index(brief, "Transcript (JSON lines"):]
		if len(transcript) > reflectionSliceBytes+64 || !strings.Contains(transcript, "[truncated]") {
			t.Fatalf("slice %d bytes", len(transcript))
		}
	}
	appendN(200) // about 830 KiB: more than four slices
	raw, err = f.call(f.root, "reflection.run", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &run); err != nil || run.SkippedTo == 0 || !run.Partial {
		t.Fatalf("skip-ahead %s %v", raw, err)
	}
	briefs = drain(3)
	if len(briefs) != reflectionMaxSlices || !strings.Contains(briefs[0], "Skipped: messages ") {
		t.Fatalf("skip-ahead took %d runs or did not name the range", len(briefs))
	}
}

// Review fix: a forced run initializes the cursor at its slice start, and a
// turn end while that run is active neither seeds nor moves the cursor.
func TestReflectionForcedRunCursorNotSkipped(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	release := make(chan struct{})
	f.setReflector(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
		select {
		case <-release:
			return provider.Result{Text: reflectionNoop}, nil
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	})
	if err := f.e.Store.Append(ctx, f.root, store.Message{Role: "user", Text: "first fact"}); err != nil {
		t.Fatal(err)
	}
	raw, err := f.call(f.root, "reflection.run", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var run reflectionRun
	if err = json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	if _, seen, _ := f.e.reflectionCursor(ctx, f.root); !seen || f.cursor().ThroughID != 0 {
		t.Fatalf("forced run did not initialize the cursor at its slice start: %+v", f.cursor())
	}
	f.turn("a later fact while the forced reflection runs")
	if got := f.cursor().ThroughID; got != 0 {
		t.Fatalf("cursor moved during the active run: %d", got)
	}
	close(release)
	f.settled("no-op")
	if got := f.cursor().ThroughID; got != run.ThroughID {
		t.Fatalf("cursor %d, want the run's slice end %d", got, run.ThroughID)
	}
}

// Review fix (fable N1): "committed" counts only main commits made by the
// reflector child, not any main movement during the run.
func TestReflectionAutoCommittedRequiresReflectorCommit(t *testing.T) {
	f := newReflectionFixture(t)
	f.setReflector(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
		if err := f.e.Memory.Write(ctx, "other.md", "primary agent edit", "unrelated"); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{Text: "claimed\n" + reflectionCommitted}, nil
	})
	f.turn("first")
	before := f.cursor()
	f.compacted()
	f.turn("second")
	f.settled("failed")
	if f.cursor().ThroughID != before.ThroughID {
		t.Fatal("cursor advanced on a committed claim without a reflector commit")
	}
}

// Review fix (fable N4): finishing a run twice (crash before the run is
// cleared) queues its child for cleanup once.
func TestReflectionCleanupQueueDeduplicated(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	run := reflectionRun{ID: "dup", Conversation: f.root, Child: "dup-child", ThroughID: 3, Status: "running"}
	for range 2 {
		if err := f.e.writeContinual(ctx, reflectionRunKey, run); err != nil {
			t.Fatal(err)
		}
		if err := f.e.finishReflection(ctx, run, "no-op", f.revision()); err != nil {
			t.Fatal(err)
		}
	}
	var cleanup []reflectionCleanup
	if err := f.e.readContinual(ctx, reflectionCleanupKey, &cleanup); err != nil || len(cleanup) != 1 {
		t.Fatalf("cleanup %+v %v", cleanup, err)
	}
}

// A reflector child whose run failed or finished stays fenced: no mutation reaches main.
func TestReflectionRetainedChildCannotMutate(t *testing.T) {
	f := newReflectionFixture(t)
	ctx := context.Background()
	base := f.revision()
	run := reflectionRun{ID: "fenced", Conversation: f.root, Child: "fenced-child", Base: base, Status: "running"}
	if err := f.e.writeContinual(ctx, reflectionChildKey+run.Child, run); err != nil {
		t.Fatal(err)
	}
	if err := f.e.writeContinual(ctx, reflectionRunKey, run); err != nil {
		t.Fatal(err)
	}
	if err := f.e.failReflection(ctx, run, "failed", ""); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct{ method, args string }{
		{"memory.write", `{"path":"bypass.md","content":"must stay off main","message":"x"}`},
		{"memory.edit", `{"path":"MEMORY.md","old_str":"# Agent memory","new_str":"# x"}`},
		{"memory.append", `{"path":"MEMORY.md","text":"x"}`},
		{"memory.delete", `{"path":"MEMORY.md","message":"x"}`},
	} {
		if _, err := f.e.capability(ctx, run.Child, call.method, json.RawMessage(call.args)); err == nil {
			t.Errorf("%s from a failed reflector succeeded", call.method)
		}
	}
	if f.revision() != base {
		t.Fatal("failed reflector changed MAIN")
	}
}

func TestReflectionBriefCarriesMemorySignalsOnlyWhenPresent(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	f.turn("first")
	f.turn("where is the tea note")
	run, _, err := f.e.Store.LatestRun(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, detail := range []string{"memory.search ok empty", "memory.search ok matches=2", "memory.read error", "recall.search ok empty", "memory.write ok"} {
		if err = f.e.Store.RecordRunEvent(ctx, store.RunEvent{RunID: run, ConversationID: f.root, Kind: "host", Status: "ok", Detail: detail}); err != nil {
			t.Fatal(err)
		}
	}
	f.compacted()
	f.turn("third")
	f.settled("no-op")
	f.compacted()
	f.turn("fourth")
	reviewWait(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.briefs) == 2
	})
	f.mu.Lock()
	first, second := f.briefs[0], f.briefs[1]
	f.mu.Unlock()
	want := "Memory lookups in the finished runs wholly inside this slice (host counts, not linked to messages): memory.read calls=1 errors=1; memory.search calls=2 empty=1 errors=0; recall.search calls=1 empty=1 errors=0\n"
	if !strings.Contains(first, want) {
		t.Fatalf("signals missing from brief %q", first)
	}
	if strings.Contains(second, "Memory lookups") {
		t.Fatalf("signals without lookups %q", second)
	}
}

// Whoever reconciles a finished run first, here reflection.settings, deletes
// the child and continues the chain to its high water, unless reflection is
// off (also when the same call turns it off) or the run predates high water.
func TestReflectionReconcilerContinuesChain(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      map[string]any
		legacy    bool
		continues bool
	}{
		{name: "settings read", args: map[string]any{}, continues: true},
		{name: "settings turned off", args: map[string]any{"trigger": "off"}},
		{name: "legacy run", args: map[string]any{}, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newReflectionFixture(t)
			f.turn("first")
			for range 70 {
				if err := f.e.Store.Append(ctx, f.root, store.Message{Role: "user", Text: strings.Repeat("x", 4000)}); err != nil {
					t.Fatal(err)
				}
			}
			slices, err := f.e.reflectionSlices(ctx, f.root, f.cursor().ThroughID, math.MaxInt64)
			if err != nil || len(slices) != 3 {
				t.Fatalf("%d slices %v", len(slices), err)
			}
			// A completed child that the host never settled: its notice
			// reached the root before it was recorded as a reflector.
			child, err := f.e.Tasks.Spawn(ctx, f.root, "finished", "You are the background reflector (synthetic)")
			if err != nil {
				t.Fatal(err)
			}
			f.quiet()
			run := reflectionRun{ID: "raced", Conversation: f.root, Child: child.ID, Base: f.revision(), ThroughID: slices[0].Through, Partial: true, HighWater: slices[1].Through, Status: "running"}
			if tc.legacy {
				run.HighWater = 0
			}
			for _, key := range []string{reflectionChildKey + child.ID, reflectionRunKey} {
				if err = f.e.writeContinual(ctx, key, run); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = f.call(f.root, "reflection.settings", tc.args); err != nil {
				t.Fatal(err)
			}
			f.childrenDeleted()
			briefs := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.briefs) }
			if !tc.continues {
				if _, active := f.run(); active || briefs() != 1 || f.cursor().ThroughID != run.ThroughID || !f.cursor().Partial {
					t.Fatalf("continued or dropped the backlog: active=%v briefs=%d cursor %+v", active, briefs(), f.cursor())
				}
				return
			}
			reviewWait(t, func() bool { _, active := f.run(); return !active && f.cursor().ThroughID == slices[1].Through })
			if f.cursor().Partial || briefs() != 2 {
				t.Fatalf("chain did not stop at its high water: briefs=%d cursor %+v", briefs(), f.cursor())
			}
		})
	}
}

// The reflector is recorded before it can run: a crash right after its
// admission leaves a child that is known as the reflector.
func TestReflectorIsRecordedBeforeItsAdmission(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	f.turn("first")
	f.compacted()
	var run, recorded reflectionRun
	f.e.ValidateModel = func(context.Context, string, string, string) error {
		return errors.Join(f.e.readContinual(ctx, reflectionRunKey, &run), f.e.readContinual(ctx, reflectionChildKey+run.Child, &recorded))
	}
	f.turn("second")
	children := f.children()
	if len(children) != 1 || run.Child != children[0].ID || run.Status != "running" || recorded != run {
		t.Fatalf("before the admission: run %+v, record %+v; children %+v", run, recorded, children)
	}
	f.settled("no-op")
	f.childrenDeleted()
}

func TestReflectionWithoutRecordStartsNoChild(t *testing.T) {
	for _, key := range []string{reflectionChildKey + "%", reflectionRunKey} {
		t.Run(key, func(t *testing.T) {
			f := newReflectionFixture(t)
			f.turn("first")
			f.compacted()
			allow := refuseState(t, f.statePath, key)
			f.turn("second")
			latest, _, err := f.e.Store.LatestRun(context.Background(), f.root)
			if err != nil {
				t.Fatal(err)
			}
			f.quiet()
			if children := f.children(); len(children) != 0 {
				t.Errorf("unrecorded reflector %+v", children)
			}
			f.notWoken(latest)
			allow()
			f.turn("third")
			f.settled("no-op")
		})
	}
}

// A refused reflector leaves no record, no backoff and a cursor that did not
// move: the next turn end starts it again.
func TestRefusedReflectorLeavesNoRecord(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	f.turn("first")
	f.turn("news")
	before := f.cursor()
	f.compacted()
	validate := f.e.ValidateModel
	f.e.ValidateModel = func(context.Context, string, string, string) error { return errors.New("model refused") }
	if _, err := f.call(f.root, "reflection.run", map[string]any{}); err == nil || !strings.Contains(err.Error(), "model refused") {
		t.Fatalf("reflection.run: %v", err)
	}
	if run, active := f.run(); active || f.cursor() != before || len(f.children()) != 0 {
		t.Fatalf("run %+v, cursor %+v -> %+v", run, before, f.cursor())
	}
	if n, err := f.e.Store.DeleteStatePrefix(ctx, reflectionChildKey); err != nil || n != 0 {
		t.Fatalf("%d reflector records left %v", n, err)
	}
	f.e.ValidateModel = validate
	f.turn("second")
	f.settled("no-op")
}

// After a crash between the record and the admission the run has no child; the
// next reconciliation ends it and frees the slot.
func TestReflectionRecordedWithoutChildIsSettled(t *testing.T) {
	f := newReflectionFixture(t)
	f.turn("first")
	if err := f.e.recordReflector(context.Background(), reflectionRun{ID: "crashed", Conversation: f.root, Child: "never-admitted", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.call(f.root, "reflection.settings", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if run, active := f.run(); active || f.cursor().LastStatus != "failed: child missing" {
		t.Fatalf("run %+v, cursor %+v", run, f.cursor())
	}
	f.turn("second")
	if _, err := f.call(f.root, "reflection.run", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	f.settled("no-op")
}

// A spawn can report an error although the child was admitted, for example
// from its commit: such a reflector keeps its record.
func TestAdmittedReflectorKeepsItsRecord(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	child, err := f.e.Tasks.Spawn(ctx, f.root, "admitted", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	run := reflectionRun{ID: "kept", Conversation: f.root, Child: child.ID, Status: "running"}
	if err = f.e.recordReflector(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err = f.e.dropUnadmittedReflector(ctx, run); err != nil {
		t.Fatal(err)
	}
	if got, reflector, err := f.e.reflectorRun(ctx, child.ID); err != nil || !reflector || got != run {
		t.Fatalf("run %+v %v %v", got, reflector, err)
	}
}

// A turn end holds reflectMu and deletes a finished reflector, a delete by the
// parent holds the task service's delete lock and waits for its subagent, and
// that subagent decides whether its goal waits for a child. None may wait for
// the first again.
func TestReflectionCleanupDuringDeleteOfGoalChild(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	if err := f.e.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	inModel, finish := make(chan struct{}), make(chan struct{})
	var first sync.Once
	f.e.Provider = reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		if strings.Contains(r.Messages[0].Text, "BLOCK") {
			first.Do(func() { close(inModel) })
			<-finish
		}
		return provider.Result{Text: "ok", Usage: &provider.Usage{}}, nil
	})
	finished, err := f.e.Tasks.Spawn(ctx, f.root, "finished", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	f.quiet()
	busy, err := f.e.Tasks.Spawn(ctx, f.root, "busy", "BLOCK")
	if err != nil {
		t.Fatal(err)
	}
	<-inModel
	if _, err = f.call(busy.ID, "goals.create", map[string]any{"objective": "synthetic", "user_requested": true}); err != nil {
		t.Fatal(err)
	}
	f.e.reflectMu.Lock() // the turn end
	defer f.e.reflectMu.Unlock()
	close(finish)
	time.Sleep(100 * time.Millisecond) // the subagent reaches its decision
	deleteCtx, stop := context.WithCancel(ctx)
	defer stop()
	deleted := make(chan error, 1)
	go func() { deleted <- f.e.Tasks.Delete(deleteCtx, f.root, busy.ID) }()
	reviewWait(t, func() bool { return errors.Is(f.e.Tasks.RequireActive(ctx, busy.ID), tasks.ErrRecipientCancelled) })
	if err = f.e.writeContinual(ctx, reflectionCleanupKey, []reflectionCleanup{{Conversation: f.root, Child: finished.ID}}); err != nil {
		t.Fatal(err)
	}
	cleaned := make(chan error, 1)
	go func() { cleaned <- f.e.cleanupReflections(ctx, f.root) }()
	select {
	case err = <-cleaned:
		if err = errors.Join(err, <-deleted); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		stop()
		t.Fatalf("deadlock; ended by cancelling the delete: %v, cleanup %v", <-deleted, <-cleaned)
	}
}

// A reflector deleted while a goal looks at its children is no reason to wait:
// it will wake nobody.
func TestGoalNeverAwaitsReflectorBeingDeleted(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	if err := f.e.Tasks.Stop(ctx); err != nil { // the reflectors stay unsettled
		t.Fatal(err)
	}
	var reflectors []string
	for i := range 50 {
		child := fmt.Sprintf("reflector-%d", i)
		if err := f.e.recordReflector(ctx, reflectionRun{ID: child, Conversation: f.root, Child: child, Status: "running"}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.e.Tasks.SpawnWithOptions(ctx, f.root, child, "synthetic", tasks.AgentOptions{ID: child}); err != nil {
			t.Fatal(err)
		}
		reflectors = append(reflectors, child)
	}
	// Many children, deleted from the last one listed, make the look long
	// enough for a delete to finish within it.
	deleted := make(chan error, 1)
	go func() {
		var err error
		for _, child := range slices.Backward(reflectors) {
			err = errors.Join(err, f.e.Tasks.Delete(ctx, f.root, child))
		}
		deleted <- err
	}()
	for {
		if awaits, err := f.e.goalAwaitsChild(ctx, f.root); err != nil || awaits {
			t.Fatalf("awaits %v %v; deletes %v", awaits, err, <-deleted)
		}
		select {
		case err := <-deleted:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}
