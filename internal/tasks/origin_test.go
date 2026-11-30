package tasks

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// originEngine starts a child and a same-conversation event from inside a run.
type originEngine struct {
	*fakeEngine
	s *Service
}

func (e *originEngine) Respond(ctx context.Context, conv, text string) (string, error) {
	if text == "child task" {
		parent, _, err := e.s.Parent(ctx, conv)
		if err != nil {
			return "", err
		}
		if _, err = e.s.SendWithMode(ctx, conv, parent, "up:"+conv, "hello parent", "follow_up"); err != nil {
			return "", err
		}
	}
	if name, ok := strings.CutPrefix(text, "start "); ok {
		if _, err := e.s.Spawn(ctx, conv, name, "child task"); err != nil {
			return "", err
		}
		if _, err := e.s.Enqueue(ctx, conv, "event:"+name, "event", store.Source{Kind: "host", Event: "bash-done"}); err != nil {
			return "", err
		}
	}
	return e.fakeEngine.Respond(ctx, conv, text)
}

// Work a run creates for its own conversation inherits that run's destination:
// a locally answered run keeps it local, a Slack-delivering run keeps Slack.
// A child's message to its parent carries the destination it was spawned with.
func TestWorkCreatedInARunInheritsItsDestination(t *testing.T) {
	e := &originEngine{fakeEngine: newFake()}
	e.s = openTest(t, e.fakeEngine, func(c *Config) {
		c.Engine = e
		c.ResolveDestination = func(_ context.Context, conv string) (string, error) {
			if strings.HasPrefix(conv, "conv-") {
				return "", nil
			}
			return conv, nil
		}
	})
	start(t, e.s)
	ctx := context.Background()
	if _, err := e.s.Enqueue(ctx, "root", "local:1", "start local", store.Source{Kind: "owner", Via: "local"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Enqueue(ctx, "root", "session-create:1", "start slack", store.Source{Kind: "agent"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"local": "", "slack": "root"}
	eventually(t, func() bool {
		var n int
		_ = e.s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE dedup_key LIKE 'event:%' AND status='completed'`).Scan(&n)
		var up int
		_ = e.s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE dedup_key LIKE 'up:%'`).Scan(&up)
		return n == 2 && up == 2
	})
	for name, destination := range want {
		var child, parent, event, up string
		if err := e.s.db.QueryRow(`SELECT id,parent_destination FROM agents WHERE name=?`, name).Scan(&child, &parent); err != nil {
			t.Fatal(err)
		}
		if err := e.s.db.QueryRow(`SELECT destination FROM work WHERE sender_id=? AND conversation_id='root'`, child).Scan(&up); err != nil {
			t.Fatal(err)
		}
		if err := e.s.db.QueryRow(`SELECT destination FROM work WHERE dedup_key=?`, "event:"+name).Scan(&event); err != nil {
			t.Fatal(err)
		}
		if parent != destination || event != destination || up != destination {
			t.Fatalf("%s run: child destination %q, event %q, child message to parent %q, want %q", name, parent, event, up, destination)
		}
	}
	if d, err := e.s.destination(ctx, "root"); err != nil || d != "root" {
		t.Fatalf("outside a run the resolver decides: %q %v", d, err)
	}
}

// A reused child's completion follows its latest assignment, not its spawn:
// spawned locally and continued from Slack it reports to Slack, and back.
func TestReusedChildCompletionFollowsLatestAssignment(t *testing.T) {
	s := openTest(t, newFake(), func(c *Config) {
		c.ResolveDestination = func(_ context.Context, conv string) (string, error) {
			if strings.HasPrefix(conv, "conv-") {
				return "", nil
			}
			return conv, nil // a Slack-bound root
		}
	})
	start(t, s)
	slack := context.Background()
	local := WithRunDestination(slack, "root", "")
	for i, c := range []struct {
		spawn, send context.Context
		want        [2]string
	}{{local, slack, [2]string{"", "root"}}, {slack, local, [2]string{"root", ""}}} {
		child, err := s.Spawn(c.spawn, "root", fmt.Sprintf("worker-%d", i), "first task")
		if err != nil {
			t.Fatal(err)
		}
		notices := func() []string {
			var got []string
			rows, _ := s.db.Query(`SELECT destination FROM work WHERE sender_id=? AND dedup_key LIKE 'completion:%' ORDER BY created_ns`, child.ID)
			defer rows.Close()
			for rows.Next() {
				var d string
				rows.Scan(&d)
				got = append(got, d)
			}
			return got
		}
		eventually(t, func() bool { return len(notices()) == 1 })
		if _, err = s.Send(c.send, "root", child.ID, "again", "second task"); err != nil {
			t.Fatal(err)
		}
		eventually(t, func() bool { return len(notices()) == 2 })
		if got := notices(); got[0] != c.want[0] || got[1] != c.want[1] {
			t.Fatalf("case %d: completion destinations %q, want %q", i, got, c.want)
		}
	}
}

// Astra's overlap: a child spawned locally gets a Slack assignment while the
// local one is still queued. The send is rejected and the local result stays
// local; a send from the same destination is accepted.
func TestChildSendFromAnotherDestinationWaitsForUnfinishedWork(t *testing.T) {
	s := openTest(t, newFake(), func(c *Config) {
		c.ResolveDestination = func(_ context.Context, conv string) (string, error) {
			if strings.HasPrefix(conv, "conv-") {
				return "", nil
			}
			return conv, nil // a Slack-bound root
		}
	})
	slack := context.Background()
	local := WithRunDestination(slack, "root", "")
	child, err := s.Spawn(local, "root", "worker", "private A")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SendWithMode(slack, "root", child.ID, "public", "public B", "follow_up"); err == nil || !strings.Contains(err.Error(), "spawn another child") {
		t.Fatalf("cross-destination send with queued work: %v", err)
	}
	if _, err = s.SendWithMode(local, "root", child.ID, "private", "private C", "follow_up"); err != nil {
		t.Fatalf("same-destination send: %v", err)
	}
	start(t, s)
	notices := func() []string {
		var got []string
		rows, _ := s.db.Query(`SELECT destination FROM work WHERE sender_id=? AND dedup_key LIKE 'completion:%' ORDER BY created_ns`, child.ID)
		defer rows.Close()
		for rows.Next() {
			var d string
			rows.Scan(&d)
			got = append(got, d)
		}
		return got
	}
	eventually(t, func() bool { return len(notices()) == 2 })
	for _, d := range notices() {
		if d != "" {
			t.Fatalf("local results rerouted: %q", notices())
		}
	}
	// Once everything is reported, the child may be reused from Slack.
	if _, err = s.SendWithMode(slack, "root", child.ID, "public-later", "public B", "follow_up"); err != nil {
		t.Fatalf("send after the child settled: %v", err)
	}
}
