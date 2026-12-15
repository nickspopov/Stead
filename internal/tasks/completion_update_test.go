package tasks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func runPending(t *testing.T, s *Service) {
	t.Helper()
	for {
		w, err := s.claim(context.Background())
		if err != nil {
			return
		}
		s.execute(context.Background(), w)
	}
}

func parentNotices(t *testing.T, s *Service, parent string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT prompt FROM work WHERE conversation_id=? AND dedup_key LIKE 'completion:%' ORDER BY created_ns`, parent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var prompt string
		if err = rows.Scan(&prompt); err != nil {
			t.Fatal(err)
		}
		out = append(out, prompt)
	}
	return out
}

func TestResumedChildFinalNotifiesParentOnceButRootDoesNot(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "[bash-done] GREEN", store.Source{}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, "root", "proc-2", "[bash-done] root", store.Source{}); err != nil {
		t.Fatal(err)
	}
	ask, err := s.Send(ctx, "root", child.ID, "ask", "status?")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	for i := 0; i < 2; i++ {
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	notices := parentNotices(t, s, "root")
	if len(notices) != 3 {
		t.Fatalf("notices %q", notices)
	}
	var askDestination string
	var askNotify bool
	if err = s.db.QueryRow(`SELECT destination,notify_parent FROM work WHERE id=?`, ask.ID).Scan(&askDestination, &askNotify); err != nil || askDestination != "" || !askNotify {
		t.Fatalf("parent A2A to a child must return to the parent, not the transport: destination=%q notify=%v %v", askDestination, askNotify, err)
	}
	if !strings.HasPrefix(notices[2], "[subagent-done builder]") || !strings.Contains(notices[2], "answer:status?") {
		t.Fatalf("parent A2A completion %q", notices[2])
	}
	update := notices[1]
	if !strings.HasPrefix(update, "[subagent-update builder]\n\nSubagent \"builder\" ("+child.ID+") update: turn completed.\nResult:") || !strings.Contains(update, "answer:[bash-done] GREEN") {
		t.Fatalf("update %q", update)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(parentNotices(t, s, "root")); got != 3 {
		t.Fatalf("parent notice handling propagated or repeated: %d", got)
	}
}

func TestChildJobResultsStayInChild(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "watcher", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	now := time.Now()
	job, err := s.Schedule(ctx, JobSpec{Name: "heartbeat", Kind: "heartbeat", Prompt: "check", ConversationID: child.ID, Timezone: "UTC", Interval: time.Hour, At: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Schedule(ctx, JobSpec{Name: "routed", Prompt: "routed", ConversationID: child.ID, Destination: "C123", Timezone: "UTC", At: now}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = s.admitDue(ctx, now.Add(time.Duration(i)*time.Hour+time.Second)); err != nil {
			t.Fatal(err)
		}
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if notices := parentNotices(t, s, "root"); len(notices) != 1 {
		t.Fatalf("child jobs woke the parent: %q", notices)
	}
	occurrences, err := s.Occurrences(ctx, job.ID)
	if err != nil || len(occurrences) != 2 || occurrences[1].Status != "completed" || occurrences[1].Result != "answer:check" {
		t.Fatalf("heartbeat occurrences %+v %v", occurrences, err)
	}
}

func TestCoordinationLaneRunsParentNoticeWhileWorkersAreBusy(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, func(c *Config) { c.Workers = 4 })
	if _, err := s.Spawn(ctx, "root", "quick", "done"); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	<-f.started
	for _, name := range []string{"a", "b", "c", "d"} {
		if _, err = s.Spawn(ctx, "root", name, "block"); err != nil {
			t.Fatal(err)
		}
	}
	waiting, err := s.Spawn(ctx, "root", "waiting", "general work")
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	blocked, notices := 0, 0
	for i := 0; i < 5; i++ {
		c := nextCall(t, f)
		switch {
		case c.text == "block":
			blocked++
		case c.conv == "root" && strings.Contains(c.text, `Subagent "quick"`):
			notices++
		default:
			t.Fatalf("unexpected call %+v", c)
		}
	}
	if blocked != 4 || notices != 1 {
		t.Fatalf("blocked=%d notices=%d", blocked, notices)
	}
	select {
	case c := <-f.started:
		t.Fatalf("reserved lane ran general work %+v", c)
	case <-time.After(50 * time.Millisecond):
	}
	if a, err := s.Observe(ctx, "root", waiting.ID); err != nil || a.Status != "pending" {
		t.Fatalf("general work %+v %v", a, err)
	}
}

func TestHasUnsettledChildrenCoversDescendantsAndUnadmittedNotices(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	check := func(conv string, want bool) {
		t.Helper()
		got, err := s.HasUnsettledChildren(ctx, conv)
		if err != nil || got != want {
			t.Fatalf("%s unsettled=%v %v, want %v", conv, got, err, want)
		}
	}
	check("root", false)
	child, err := s.Spawn(ctx, "root", "child", "one")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	check("root", true)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	check("root", false)
	if _, err = s.Spawn(ctx, child.ID, "grand", "two"); err != nil {
		t.Fatal(err)
	}
	check("root", true)
	check(child.ID, true)
	for i := 0; i < 2; i++ {
		runPending(t, s)
		check("root", true)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check("root", false)
	check(child.ID, false)
}

func TestNestedNoticeContinuationReportsUpwardOnce(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	middle, err := s.Spawn(ctx, "root", "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := s.Spawn(ctx, middle.ID, "leaf", "build")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// middle's kickoff ends while leaf still runs: it waits, and the turn woken
	// by leaf's notice is its one completion.
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.HasPrefix(notices[0], "[subagent-done middle]\n\nSubagent \"middle\" ("+middle.ID+") completed.") || !strings.Contains(notices[0], `Subagent "leaf"`) {
		t.Fatalf("root notices %q", notices)
	}
	var leafWork, pending int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=?`, leaf.ID).Scan(&leafWork); err != nil || leafWork != 1 {
		t.Fatalf("downward work %d %v", leafWork, err)
	}
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE status='pending' OR (notify_parent=1 AND notified=0)`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("unsettled cascade %d %v", pending, err)
	}
}

func TestChildWatchChangeStaysQuietAndHasPendingInput(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "watcher", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.HasPendingInput(ctx, child.ID); err != nil || !pending {
		t.Fatalf("pending kickoff %v %v", pending, err)
	}
	runPending(t, s)
	if pending, err := s.HasPendingInput(ctx, child.ID); err != nil || pending {
		t.Fatalf("answered kickoff %v %v", pending, err)
	}
	path := filepath.Join(t.TempDir(), "state")
	if err = os.WriteFile(path, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err = s.Schedule(ctx, JobSpec{Name: "w", Kind: "watch", ConversationID: child.ID, Interval: time.Hour, At: now, Timezone: "UTC", Watch: &WatchSpec{Kind: "file", Target: path}}); err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"one", "two", "two"} {
		if err = os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err = s.admitDue(ctx, now.Add(time.Duration(i)*time.Hour+time.Second)); err != nil {
			t.Fatal(err)
		}
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if notices := parentNotices(t, s, "root"); len(notices) != 1 {
		t.Fatalf("child watch woke the parent: %q", notices)
	}
}

func TestCoordinationLaneRunsLeafBashDoneWhileWorkersAreBusy(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, func(c *Config) { c.Workers = 4 })
	leaf, err := s.Spawn(ctx, "root", "leaf", "done")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	for len(f.started) > 0 {
		<-f.started
	}
	for _, name := range []string{"a", "b", "c", "d"} {
		if _, err = s.Spawn(ctx, "other", name, "block"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Enqueue(ctx, leaf.ID, "proc-1", "[bash-done] GREEN", store.Source{}); err != nil {
		t.Fatal(err)
	}
	start(t, s)
	blocked, resumed := 0, 0
	for blocked < 4 || resumed < 1 {
		switch c := nextCall(t, f); {
		case c.text == "block":
			blocked++
		case c.conv == leaf.ID && c.text == "[bash-done] GREEN":
			resumed++
		case c.conv == "root":
			// The resumed final's parent notice may run in the lane meanwhile.
		default:
			t.Fatalf("unexpected call %+v", c)
		}
	}
}

func TestChildProviderFailureStreakRejectsSendUntilSuccess(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "flaky", "fail")
	if err != nil {
		t.Fatal(err)
	}
	settle := func() {
		runPending(t, s)
		if err := s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	notices := parentNotices(t, s, "root")
	if len(notices) != 1 || !strings.Contains(notices[0], "provider failures in a row: 1.") || strings.Contains(notices[0], "rejected") {
		t.Fatalf("first failure notice %q", notices)
	}
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "fail", store.Source{}); err != nil {
		t.Fatal(err)
	}
	settle()
	notices = parentNotices(t, s, "root")
	if len(notices) != 2 || !strings.Contains(notices[1], "provider failures in a row: 2.") || !strings.Contains(notices[1], "Do not resend: agents.send to it is rejected") {
		t.Fatalf("second failure notice %q", notices)
	}
	_, err = s.Send(ctx, "root", child.ID, "retry", "again")
	if err == nil || err.Error() != "tasks: child flaky failed on its provider 2 times in a row; do not resend: spawn a replacement child with another model (agents.spawn model=...) or ask the owner" {
		t.Fatalf("send to failing child: %v", err)
	}
	if _, err = s.Enqueue(ctx, child.ID, "proc-2", "recovered", store.Source{}); err != nil {
		t.Fatal(err)
	}
	settle()
	if _, err = s.Send(ctx, "root", child.ID, "retry", "again"); err != nil {
		t.Fatalf("send after success: %v", err)
	}
}

func TestCoordinationLanePrefersParentNoticeOverOlderHostEvent(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	leaf, err := s.Spawn(ctx, "root", "leaf", "done")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if _, err = s.Enqueue(ctx, leaf.ID, "proc-1", "[bash-done] GREEN", store.Source{}); err != nil {
		t.Fatal(err)
	}
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := s.claimLane(ctx, true)
	if err != nil || w.conv != "root" || !strings.HasPrefix(w.prompt, "[subagent-done leaf]\n\nSubagent \"leaf\"") {
		t.Fatalf("lane claimed %+v %v, want the parent notice", w, err)
	}
}

func TestProviderFailureStreakExpiresAndUpwardSendIsNeutral(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "flaky", "fail")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if _, err = s.Enqueue(ctx, child.ID, "proc-1", "fail", store.Source{}); err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	grand, err := s.Spawn(ctx, child.ID, "helper", "later")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Send(ctx, grand.ID, child.ID, "up", "report")
	if err == nil || err.Error() != "tasks: parent flaky: its provider failed 2 times in a row recently; wait or ask the owner" {
		t.Fatalf("upward send to failing parent: %v", err)
	}
	if _, err = s.Send(ctx, "root", child.ID, "down", "retry"); err == nil || !strings.Contains(err.Error(), "spawn a replacement child") {
		t.Fatalf("downward send to failing child: %v", err)
	}
	if _, err = s.db.Exec(`UPDATE work SET finished_ns=finished_ns-? WHERE conversation_id=?`, int64(providerFailureWindow+time.Minute), child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "root", child.ID, "down", "retry"); err != nil {
		t.Fatalf("send after the failure window: %v", err)
	}
}
