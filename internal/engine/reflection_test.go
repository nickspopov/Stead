package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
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
	mu        sync.Mutex
	reflector func(context.Context, provider.Request) (provider.Result, error)
	briefs    []string
}

func newReflectionFixture(t *testing.T) *reflectionFixture {
	t.Helper()
	f := &reflectionFixture{t: t}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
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
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, Workers: 2, PollInterval: time.Millisecond, DeleteConversation: e.DeleteAgentConversation})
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

// settled waits until the run left "running" and the root notice turn finished.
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
	// The compaction seen while busy stayed armed: the notice turn end starts
	// the next run, which takes the rest of the backlog.
	reviewWait(t, func() bool {
		_, active := f.run()
		return !active && len(f.children()) == 2 && f.cursor().CompactionNS == compactionClock
	})
	f.quiet()
	// Both notice turns are over, so the next root turn end deletes both children.
	f.turn("fifth")
	for _, child := range f.children() {
		if child.Status != "deleted" {
			t.Fatalf("successful child kept: %+v", f.children())
		}
	}
	var cleanup []reflectionCleanup
	if err := f.e.readContinual(ctx, reflectionCleanupKey, &cleanup); err != nil || len(cleanup) != 0 {
		t.Fatalf("cleanup queue %+v %v", cleanup, err)
	}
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
	f.settled("failed")
	cursor := f.cursor()
	if cursor.ThroughID != before.ThroughID || cursor.RetryAfterRuns < reflectionBackoffRuns {
		t.Fatalf("failure advanced or no backoff: %+v", cursor)
	}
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
	// drain waits until the partial chain, re-armed at each notice turn end, is done.
	drain := func(from int) []string {
		reviewWait(t, func() bool { _, active := f.run(); return !active && !f.cursor().Partial })
		f.quiet()
		f.mu.Lock()
		defer f.mu.Unlock()
		return append([]string(nil), f.briefs[from:]...)
	}
	appendN(70) // about 290 KiB: three slices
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
