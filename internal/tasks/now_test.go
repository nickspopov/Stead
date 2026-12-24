package tasks

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestNowAgentsKeepsActiveRoutesAndBoundsRecent(t *testing.T) {
	s := openTest(t, newFake(), nil)
	ctx := context.Background()
	now := time.Now()
	agent := func(id, parent, status, deferred string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO agents(id,parent_id,name,status,deferred_work) VALUES(?,?,?,?,?)`, id, parent, id, status, deferred); err != nil {
			t.Fatal(err)
		}
	}
	work := func(conv, status string, finished time.Time) {
		t.Helper()
		var ns int64
		if !finished.IsZero() {
			ns = finished.UnixNano()
		}
		if _, err := s.db.Exec(`INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,finished_ns) VALUES(?,?,'p',?,0,0,?)`, id(), conv, status, ns); err != nil {
			t.Fatal(err)
		}
	}
	// An old tree, spawned first: a long settled parent with a running grandchild.
	agent("old", "root-old", "completed", "")
	work("old", "completed", now.Add(-30*24*time.Hour))
	agent("old-child", "old", "running", "")
	work("old-child", "running", time.Time{})
	agent("waiter", "root-old", "completed", "work")
	agent("shell-owner", "root-old", "completed", "")
	work("shell-owner", "completed", now.Add(-48*time.Hour))
	agent("stale", "root-old", "failed", "")
	work("stale", "failed", now.Add(-25*time.Hour))
	agent("gone", "root-old", "deleted", "")
	agent("never-ran", "root-old", "cancelled", "")
	// A newer tree with more settled agents than the bound.
	for i := range 300 {
		name := fmt.Sprintf("done-%03d", i)
		agent(name, "root-new", "completed", "")
		work(name, "completed", now.Add(-time.Duration(i)*time.Minute))
	}
	agents, truncated, err := s.NowAgents(ctx, now.Add(-24*time.Hour), 256, []string{"shell-owner", "root-new"})
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(agents) != 4+256 {
		t.Fatalf("truncated=%v len=%d", truncated, len(agents))
	}
	got := map[string]NowAgent{}
	for _, a := range agents {
		got[a.ID] = a
	}
	for _, id := range []string{"stale", "gone", "never-ran", "done-256"} {
		if _, ok := got[id]; ok {
			t.Fatalf("%s must be left out", id)
		}
	}
	if a := got["done-255"]; a.Active || a.FinishedAt.IsZero() || a.RootID != "root-new" || a.Depth != 1 {
		t.Fatalf("newest settled agents are kept: %+v", a)
	}
	want := []struct {
		id     string
		depth  int
		active bool
	}{{"old", 1, false}, {"shell-owner", 1, false}, {"waiter", 1, true}, {"old-child", 2, true}}
	for i, w := range want {
		if a := agents[i]; a.ID != w.id || a.RootID != "root-old" || a.Depth != w.depth || a.Active != w.active {
			t.Fatalf("active tree first, parents before children, siblings by name: %d %+v", i, a)
		}
	}
	if agents[0].FinishedAt.IsZero() || agents[2].Status != "waiting" {
		t.Fatalf("route and waiting agents: %+v %+v", agents[0], agents[2])
	}
}

func TestNowAgentsDatesCancellationOfQueuedChild(t *testing.T) {
	s := openTest(t, newFake(), nil)
	ctx := context.Background()
	child, err := s.Spawn(ctx, "root", "queued", "task")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	if err = s.Cancel(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	agents, truncated, err := s.NowAgents(ctx, before, 256, nil)
	if err != nil || truncated || len(agents) != 1 || agents[0].Status != "cancelled" || agents[0].Active || agents[0].FinishedAt.Before(before) {
		t.Fatalf("cancelled child %+v %v %v", agents, truncated, err)
	}
}

func TestNowAgentsAfterRestart(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	a, err := s.Spawn(ctx, "parent", "worker", "brief")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	since := time.Now().Add(-time.Hour)
	start(t, recovered)
	agents, _, err := recovered.NowAgents(ctx, since, 256, nil)
	if err != nil || len(agents) != 1 || agents[0].ID != a.ID || agents[0].Status != "interrupted" || agents[0].FinishedAt.Before(since) {
		t.Fatalf("interrupted child missing from recent work: %+v %v", agents, err)
	}
}

// stoppingEngine ends a cancelled run only once it is let go.
type stoppingEngine struct {
	*fakeEngine
	release chan struct{}
}

func (e *stoppingEngine) Respond(ctx context.Context, conv, text string) (string, error) {
	e.started <- call{conv, text}
	<-ctx.Done()
	<-e.release
	return "", ctx.Err()
}

// A cancelled child is active, without an end, for as long as its run takes to
// stop. ChildStopped comes when the end can be read.
func TestCancelledChildReportsItsEnd(t *testing.T) {
	ctx := context.Background()
	engine := &stoppingEngine{newFake(), make(chan struct{})}
	release := sync.OnceFunc(func() { close(engine.release) })
	stopped := make(chan [2]string, 2)
	s := openTest(t, engine.fakeEngine, func(c *Config) {
		c.Engine = engine
		c.ChildStopped = func(parent, child string) { stopped <- [2]string{parent, child} }
	})
	t.Cleanup(release) // before the service closes, also after a failure
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	child, err := s.Spawn(ctx, "root", "worker", "work")
	if err != nil {
		t.Fatal(err)
	}
	<-engine.started
	if err = s.Cancel(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	read := func() NowAgent {
		t.Helper()
		agents, _, err := s.NowAgents(ctx, time.Now().Add(-time.Hour), 10, nil)
		if err != nil || len(agents) != 1 || agents[0].Status != "cancelled" {
			t.Fatalf("%+v %v", agents, err)
		}
		return agents[0]
	}
	if a := read(); !a.Active || !a.FinishedAt.IsZero() || len(stopped) != 0 {
		t.Fatalf("still stopping: %+v, %d reports", a, len(stopped))
	}
	release()
	select {
	case got := <-stopped:
		if got != [2]string{"root", child.ID} {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the end was not reported")
	}
	if a := read(); a.Active || a.FinishedAt.IsZero() {
		t.Fatalf("stopped: %+v", a)
	}
}
