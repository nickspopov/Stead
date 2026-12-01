package tasks

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func completionRows(t *testing.T, s *Service, workID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE dedup_key=?`, "completion:"+workID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestParentSendToFinishedChildNotifiesParentOnce(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	mid, err := s.Spawn(ctx, "root", "mid", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := s.Spawn(ctx, "root", "peer", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := s.Spawn(ctx, mid.ID, "leaf", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := len(parentNotices(t, s, "root"))
	ask, err := s.Send(ctx, "root", mid.ID, "continue", "more")
	if err != nil {
		t.Fatal(err)
	}
	upward, err := s.Send(ctx, leaf.ID, mid.ID, "up", "from leaf")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := s.Send(ctx, peer.ID, mid.ID, "side", "from peer")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   string
		want bool
	}{{ask.ID, true}, {upward.ID, false}, {sibling.ID, false}} {
		var notify bool
		if err = s.db.QueryRow(`SELECT notify_parent FROM work WHERE id=?`, c.id).Scan(&notify); err != nil || notify != c.want {
			t.Fatalf("notify_parent %s=%v %v, want %v", c.id, notify, err, c.want)
		}
	}
	runPending(t, s)
	if unsettled, err := s.HasUnsettledChildren(ctx, "root"); err != nil || !unsettled {
		t.Fatalf("finished parent message before its notice must stay unsettled: %v %v", unsettled, err)
	}
	for i := 0; i < 2; i++ {
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	notices := parentNotices(t, s, "root")
	if len(notices) != before+1 || completionRows(t, s, ask.ID) != 1 {
		t.Fatalf("notices %q", notices)
	}
	if got := notices[before]; !strings.HasPrefix(got, "[subagent-done mid]") || !strings.Contains(got, "answer:more") {
		t.Fatalf("completion %q", got)
	}
	if completionRows(t, s, upward.ID) != 0 || completionRows(t, s, sibling.ID) != 0 {
		t.Fatal("upward or sibling message echoed to a parent")
	}
}

func TestParentMessageSteeredIntoRunningChildNotifiesOnce(t *testing.T) {
	ctx := context.Background()
	engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	child, err := s.Spawn(ctx, "root", "builder", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := s.Spawn(ctx, "root", "peer", "kickoff")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	runPending(t, s)
	before := len(parentNotices(t, s, "root"))
	// steerParent runs primary with a parent message absorbed at a safe point.
	steerParent := func(primary work, key string) Admission {
		t.Helper()
		ask, err := s.Send(ctx, "root", child.ID, key, "steered")
		if err != nil {
			t.Fatal(err)
		}
		steered, err := s.SteerExcept(ctx, child.ID, "task:"+primary.id, func(key, _ string, _ store.Source, _ *FinalDelivery) error {
			engine.receipts[key] = "running"
			return nil
		})
		if err != nil || !steered {
			t.Fatalf("steer %v %v", steered, err)
		}
		s.execute(ctx, primary)
		engine.receipts["task:"+ask.ID] = "completed"
		if err = s.reconcileSteering(ctx, false); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err = s.notifyParents(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if n := completionRows(t, s, ask.ID); n != 0 {
			t.Fatalf("steered receipt notified separately: %d", n)
		}
		if n := completionRows(t, s, primary.id); n != 1 {
			t.Fatalf("absorbing run completions %d, want 1", n)
		}
		return ask
	}
	// Primary is the parent's own message: one [subagent-done].
	if _, err = s.Send(ctx, "root", child.ID, "first", "first"); err != nil {
		t.Fatal(err)
	}
	primary, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	steerParent(primary, "steer-1")
	runPending(t, s)
	// Primary is a sibling message that alone would not notify: it inherits the
	// parent's duty as a done notice, delivered even when the final is empty.
	for i, text := range []string{"from peer", "silent"} {
		if _, err = s.Send(ctx, peer.ID, child.ID, "side-"+text, text); err != nil {
			t.Fatal(err)
		}
		if primary, err = s.claim(ctx); err != nil {
			t.Fatal(err)
		}
		steerParent(primary, fmt.Sprintf("steer-%d", i+2))
		runPending(t, s)
	}
	notices := parentNotices(t, s, "root")
	if len(notices) != before+3 || !strings.Contains(notices[before+1], "answer:from peer") {
		t.Fatalf("notices %q", notices[before:])
	}
	for _, n := range notices[before:] {
		if !strings.HasPrefix(n, "[subagent-done builder]") {
			t.Fatalf("parent-message run labelled %q", n)
		}
	}
}
