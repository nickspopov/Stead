package tasks

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// commandEngine is the fake engine with commands a test marks as running.
type commandEngine struct {
	*fakeEngine
	mu      sync.Mutex
	running map[string]bool
}

func (c *commandEngine) CommandsUnsettled(_ context.Context, conversation string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[conversation], nil
}

func (c *commandEngine) set(conversation string, running bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[conversation] = running
}

func newCommandEngine() *commandEngine {
	return &commandEngine{fakeEngine: newFake(), running: map[string]bool{}}
}

func openCommands(t *testing.T, path string) (*Service, *commandEngine) {
	t.Helper()
	engine := newCommandEngine()
	if path == "" {
		path = filepath.Join(t.TempDir(), "tasks.db")
	}
	s, err := Open(Config{Path: path, Engine: engine, Workers: 1, PollInterval: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, engine
}

// settle runs pending work and admits parent notices until nothing changes.
func settle(t *testing.T, s *Service) {
	t.Helper()
	for i := 0; i < 4; i++ {
		runPending(t, s)
		if err := s.notifyParents(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func agentStatusOf(t *testing.T, s *Service, parent, id string) string {
	t.Helper()
	agents, err := s.Collect(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.ID == id {
			return a.Status
		}
	}
	t.Fatalf("agent %s not found", id)
	return ""
}

func unsettled(t *testing.T, s *Service, conversation string) bool {
	t.Helper()
	children, err := s.HasUnsettledChildren(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	subtree, err := s.SubtreeUnsettled(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	if children != subtree {
		t.Fatalf("HasUnsettledChildren %v, SubtreeUnsettled %v", children, subtree)
	}
	return children
}

func TestChildWithRunningCommandsWaitsAndCompletesOnce(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if notices := parentNotices(t, s, "root"); len(notices) != 0 {
		t.Fatalf("a child with running commands notified its parent: %q", notices)
	}
	if status := agentStatusOf(t, s, "root", child.ID); status != "waiting" {
		t.Fatalf("status %q", status)
	}
	if !unsettled(t, s, "root") {
		t.Fatal("a waiting child counts as settled")
	}
	// A turn that ends while a command still runs stays silent, even with text.
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "[bash-done]\n\nfirst", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if notices := parentNotices(t, s, "root"); len(notices) != 0 {
		t.Fatalf("a waiting child's turn notified its parent: %q", notices)
	}
	// The turn that ends with nothing running is the completion, even when empty.
	engine.set(child.ID, false)
	done, err := s.Enqueue(ctx, child.ID, "proc-2", "[bash-done]\n\nsilent", store.Source{Kind: "host", Event: "bash-done"})
	if err != nil {
		t.Fatal(err)
	}
	if d, _, err := s.FinalDelivery(ctx, "task:"+done.ID); err != nil || !d.ParentEvenEmpty {
		t.Fatalf("a waiting child's final text is not its report: %+v %v", d, err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done builder]\n\nSubagent \"builder\" ("+child.ID+") completed.") {
		t.Fatalf("notices %q", notices)
	}
	if status := agentStatusOf(t, s, "root", child.ID); status != "completed" {
		t.Fatalf("status %q", status)
	}
	if unsettled(t, s, "root") {
		t.Fatal("a completed child still counts as unsettled")
	}
	// Later host-event turns are updates again, as before.
	if _, err = s.Enqueue(ctx, child.ID, "proc-3", "[bash-done]\n\nlater", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if notices = parentNotices(t, s, "root"); len(notices) != 2 || !strings.HasPrefix(notices[1], "[subagent-update builder]") {
		t.Fatalf("notices %q", notices)
	}
}

func TestWaitingChildAnswersItsParentAsUpdate(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if _, err = s.Send(ctx, "root", child.ID, "ask", "status?"); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-update builder]\n\nSubagent \"builder\" ("+child.ID+") update: turn completed. Its task still runs") || !strings.Contains(notices[0], "answer:status?") {
		t.Fatalf("notices %q", notices)
	}
	if status := agentStatusOf(t, s, "root", child.ID); status != "waiting" || !unsettled(t, s, "root") {
		t.Fatalf("an answer ended the wait: %q", status)
	}
	engine.set(child.ID, false)
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "[bash-done]\n\nGREEN", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices = parentNotices(t, s, "root")
	if len(notices) != 2 || !strings.HasPrefix(notices[1], "[subagent-done builder]") || !strings.Contains(notices[1], ") completed.\nResult:\nanswer:GREEN") {
		t.Fatalf("notices %q", notices)
	}
}

func TestChildWaitsForItsChildren(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	middle, err := s.Spawn(ctx, "root", "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := s.Spawn(ctx, middle.ID, "leaf", "fail")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil || w.conv != middle.ID {
		t.Fatalf("claimed %+v %v", w, err)
	}
	s.execute(ctx, w)
	if status := agentStatusOf(t, s, "root", middle.ID); status != "waiting" {
		t.Fatalf("middle %q", status)
	}
	// A failed grandchild still notifies its parent, which then completes.
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done middle]") || !strings.Contains(notices[0], `Subagent "leaf" (`+leaf.ID+`) failed`) {
		t.Fatalf("notices %q", notices)
	}
}

func TestWaitingChildIsWokenWhenWorkEndsWithoutEvent(t *testing.T) {
	ctx := withRunOrigin(context.Background(), "root", store.Source{RequestID: "parent-request"})
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.HasPendingInput(ctx, child.ID); err != nil || pending {
		t.Fatalf("woke a child whose command still runs: %v %v", pending, err)
	}
	// The command was killed or lost: no [bash-done] comes.
	engine.set(child.ID, false)
	for i := 0; i < 2; i++ {
		if err = s.wakeWaiting(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var wakes int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=? AND prompt=? AND json_extract(source,'$.origin_request_id')='parent-request'`, child.ID, WaitEnded).Scan(&wakes); err != nil || wakes != 1 {
		t.Fatalf("wakes %d %v", wakes, err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done builder]") || !strings.Contains(notices[0], "answer:Nothing you were waiting on is running any more") {
		t.Fatalf("notices %q", notices)
	}
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.HasPendingInput(ctx, child.ID); err != nil || pending {
		t.Fatalf("woke a completed child: %v %v", pending, err)
	}
}

func TestWaitingChildIsWokenWhenItsChildIsCancelled(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	middle, err := s.Spawn(ctx, "root", "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := s.Spawn(ctx, middle.ID, "leaf", "build")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil || w.conv != middle.ID {
		t.Fatalf("claimed %+v %v", w, err)
	}
	s.execute(ctx, w)
	if err = s.Cancel(ctx, middle.ID, leaf.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.Contains(notices[0], "answer:Nothing you were waiting on is running any more") {
		t.Fatalf("notices %q", notices)
	}
}

func TestWaitingSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, engine := openCommands(t, path)
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	// The host restarted; its ordinary commands did not survive.
	s, _ = openCommands(t, path)
	if status := agentStatusOf(t, s, "root", child.ID); status != "waiting" || !unsettled(t, s, "root") {
		t.Fatalf("after restart: %q", status)
	}
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if notices := parentNotices(t, s, "root"); len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done builder]") {
		t.Fatalf("notices %q", notices)
	}
}

func TestWaitingChildFailureAndCancellation(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	failing, err := s.Spawn(ctx, "root", "failing", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := s.Spawn(ctx, "root", "cancelled", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(failing.ID, true)
	engine.set(cancelled.ID, true)
	settle(t, s)
	// A failed turn of a waiting child is its report, though commands still run.
	if _, err = s.Enqueue(ctx, failing.ID, "proc-1", "[bash-done]\n\nfail", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, "root", cancelled.ID); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	engine.set(cancelled.ID, false)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done failing]") || !strings.Contains(notices[0], ") failed.") {
		t.Fatalf("notices %q", notices)
	}
	if status := agentStatusOf(t, s, "root", failing.ID); status != "failed" {
		t.Fatalf("failing %q", status)
	}
	var deferred string
	if err = s.db.QueryRow(`SELECT deferred_work FROM agents WHERE id=?`, cancelled.ID).Scan(&deferred); err != nil || deferred != "" {
		t.Fatalf("cancel kept the waiting flag %q %v", deferred, err)
	}
	if unsettled(t, s, "root") {
		t.Fatal("cancelled or failed children still count as unsettled")
	}
}

func TestStopSubtreeCancelsWaitingChild(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	_, stopped, err := s.StopSubtree(ctx, "root")
	if err != nil || len(stopped) != 1 || stopped[0] != child.ID {
		t.Fatalf("stopped %v %v", stopped, err)
	}
	engine.set(child.ID, false)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.HasPendingInput(ctx, child.ID); err != nil || pending || unsettled(t, s, "root") {
		t.Fatalf("a stopped child was woken or still counts: %v %v", pending, err)
	}
}

func TestCrashDuringWakeTurnGivesOneTerminalNotice(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, engine := openCommands(t, path)
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	engine.set(child.ID, false)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	if w, err := s.claim(ctx); err != nil || w.prompt != WaitEnded {
		t.Fatalf("claimed %+v %v", w, err)
	}
	// The host dies while the wake turn runs.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ = openCommands(t, path)
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		busy, err := s.HasUnsettledChildren(ctx, "root")
		if err != nil {
			t.Fatal(err)
		}
		if len(parentNotices(t, s, "root")) > 0 && !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no terminal notice: %q", parentNotices(t, s, "root"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done builder]\n\nSubagent \"builder\" ("+child.ID+") interrupted.") {
		t.Fatalf("notices %q", notices)
	}
	if n := engine.count(); n != 1 {
		t.Fatalf("the interrupted wake was replayed: %d engine calls", n)
	}
}

func TestCancelledWakeIsReplaced(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	engine.set(child.ID, false)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	var wake string
	if err = s.db.QueryRow(`SELECT id FROM work WHERE conversation_id=? AND status='pending'`, child.ID).Scan(&wake); err != nil {
		t.Fatal(err)
	}
	if outcomes, err := s.CancelPending(ctx, child.ID, []string{wake}); err != nil || outcomes[wake] != QueueCancelled {
		t.Fatalf("cancel %v %v", outcomes, err)
	}
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if notices := parentNotices(t, s, "root"); len(notices) != 1 || !strings.Contains(notices[0], "answer:Nothing you were waiting on is running any more") {
		t.Fatalf("notices %q", notices)
	}
}

// A result already admitted to the child's queue when its turn ends is still
// pending work: the turn that handles it reports the completion.
func TestQueuedResultDefersCompletion(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Spawn(ctx, "root", "other", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Agent{child, other} {
		w, err := s.claim(ctx)
		if err != nil || w.conv != c.ID {
			t.Fatalf("claimed %+v %v", w, err)
		}
		if c.ID == child.ID {
			_, err = s.Enqueue(ctx, c.ID, "proc-1", "[bash-done]\n\nexit 7", store.Source{Kind: "host", Event: "bash-done"})
		} else {
			// An unrelated event in the queue does not hold the completion.
			_, err = s.Enqueue(ctx, c.ID, "watch-1", "[watch x]\n\nchanged", store.Source{Kind: "host", Event: "watch"})
		}
		if err != nil {
			t.Fatal(err)
		}
		s.execute(ctx, w)
	}
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if notices := parentNotices(t, s, "root"); len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done other]") {
		t.Fatalf("before the queued exit ran: %q", notices)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	var builder []string
	for _, n := range notices {
		if strings.Contains(n, "builder") {
			builder = append(builder, n)
		}
	}
	if len(builder) != 1 || !strings.HasPrefix(builder[0], "[subagent-done builder]") || !strings.Contains(builder[0], "answer:exit 7") {
		t.Fatalf("notices %q", notices)
	}
}

func TestQueuedChildNoticeDefersCompletion(t *testing.T) {
	ctx := context.Background()
	s, _ := openCommands(t, "")
	middle, err := s.Spawn(ctx, "root", "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spawn(ctx, middle.ID, "leaf", "build"); err != nil {
		t.Fatal(err)
	}
	kickoff, err := s.claim(ctx)
	if err != nil || kickoff.conv != middle.ID {
		t.Fatalf("claimed %+v %v", kickoff, err)
	}
	leaf, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, leaf)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, kickoff)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if notices := parentNotices(t, s, "root"); len(notices) != 0 {
		t.Fatalf("middle reported before reading leaf's result: %q", notices)
	}
	settle(t, s)
	if notices := parentNotices(t, s, "root"); len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done middle]") || !strings.Contains(notices[0], `Subagent "leaf"`) {
		t.Fatalf("notices %q", notices)
	}
}

func TestParentQuestionSteeredIntoKickoffIsAnswered(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	for _, brief := range []string{"kickoff", "silent"} {
		child, err := s.Spawn(ctx, "root", brief, brief)
		if err != nil {
			t.Fatal(err)
		}
		w, err := s.claim(ctx)
		if err != nil || w.conv != child.ID {
			t.Fatalf("claimed %+v %v", w, err)
		}
		engine.set(child.ID, true)
		if _, err = s.Send(ctx, "root", child.ID, "ask", "status?"); err != nil {
			t.Fatal(err)
		}
		steered, err := s.SteerExcept(ctx, child.ID, "task:"+w.id, func(string, string, store.Source, *FinalDelivery) error { return nil })
		if err != nil || !steered {
			t.Fatalf("steer %v %v", steered, err)
		}
		s.execute(ctx, w)
		if status := agentStatusOf(t, s, "root", child.ID); status != "waiting" {
			t.Fatalf("%s: %q", brief, status)
		}
	}
	if err := s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	// The answer is an update; an empty answer stays silent, as empty updates do.
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-update kickoff]") || !strings.Contains(notices[0], "answer:kickoff") {
		t.Fatalf("notices %q", notices)
	}
}

func TestStoppedWaitingChildReportsToItsParent(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if err = s.CancelConversation(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done builder]\n\nSubagent \"builder\" ("+child.ID+") interrupted.") || !strings.Contains(notices[0], "Error: stopped by owner") {
		t.Fatalf("notices %q", notices)
	}
	if unsettled(t, s, "root") {
		t.Fatal("a stopped child still counts as unsettled")
	}
}

// Round 4 regressions: a Stop of a waiting child gives exactly one terminal
// notice, as its own outbox entry, written in one transaction.

func TestR3StopAfterParentAnswer(t *testing.T) {
	ctx := context.Background()
	s, engine := openCommands(t, "")
	child, err := s.Spawn(ctx, "root", "worker", "start")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if _, err = s.Send(ctx, "root", child.ID, "ask", "configuration?"); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if err = s.CancelConversation(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, false)
	settle(t, s)
	if err = s.wakeWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	notices := parentNotices(t, s, "root")
	if len(notices) != 2 || !strings.HasPrefix(notices[0], "[subagent-update worker]") || !strings.HasPrefix(notices[1], "[subagent-done worker]\n\nSubagent \"worker\" ("+child.ID+") interrupted.") || !strings.Contains(notices[1], "Error: stopped by owner") {
		t.Fatalf("notices %q", notices)
	}
	if unsettled(t, s, "root") {
		t.Fatal("root unsettled after the stop notice")
	}
}

// A Stop that fails at its last write leaves nothing behind: the child still
// waits, and after a restart it reports exactly once.
func TestR3CrashBetweenStopWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, engine := openCommands(t, path)
	child, err := s.Spawn(ctx, "root", "worker", "start")
	if err != nil {
		t.Fatal(err)
	}
	engine.set(child.ID, true)
	settle(t, s)
	if _, err = s.db.Exec(`CREATE TRIGGER failclear BEFORE UPDATE OF deferred_work ON agents WHEN OLD.deferred_work<>'' AND NEW.deferred_work='' BEGIN SELECT RAISE(FAIL,'simulate crash boundary'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.CancelConversation(ctx, child.ID); err == nil {
		t.Fatal("expected the injected fault")
	}
	if _, err = s.db.Exec(`DROP TRIGGER failclear`); err != nil {
		t.Fatal(err)
	}
	var partial int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=? AND status IN ('interrupted','cancelled')`, child.ID).Scan(&partial); err != nil || partial != 0 {
		t.Fatalf("a failed stop left %d rows %v", partial, err)
	}
	if status := agentStatusOf(t, s, "root", child.ID); status != "waiting" {
		t.Fatalf("status %q", status)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ = openCommands(t, path)
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return len(parentNotices(t, s, "root")) > 0 })
	time.Sleep(100 * time.Millisecond)
	if notices := parentNotices(t, s, "root"); len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done worker]") {
		t.Fatalf("notices %q", notices)
	}
}

type receiptCommands struct {
	*receiptEngine
	busy bool
}

func (e *receiptCommands) CommandsUnsettled(context.Context, string) (bool, error) {
	return e.busy, nil
}

// The stop notice is its own work: restart recovery cannot match it to the
// waiting turn's committed engine answer and report "completed".
func TestR3RestartAfterStopBeforeNotice(t *testing.T) {
	ctx := context.Background()
	engine := &receiptCommands{receiptEngine: newReceiptEngine(t), busy: true}
	cfg := Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: engine, Workers: 1, PollInterval: 2 * time.Millisecond}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.Spawn(ctx, "root", "worker", "still testing")
	if err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	if err = s.CancelConversation(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	engine.busy = false
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(cfg); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return len(parentNotices(t, s, "root")) > 0 })
	time.Sleep(100 * time.Millisecond)
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.Contains(notices[0], ") interrupted.") || agentStatusOf(t, s, "root", child.ID) != "interrupted" {
		t.Fatalf("notices %q child %s", notices, agentStatusOf(t, s, "root", child.ID))
	}
}
