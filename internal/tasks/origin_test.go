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

// continuationEngine starts a child from an owner input and, nested, another
// child from the turn that reports the first one done.
type continuationEngine struct {
	*fakeEngine
	s *Service
}

func (e *continuationEngine) Respond(ctx context.Context, conv, text string) (string, error) {
	switch {
	case strings.HasPrefix(text, "start "):
		if _, err := e.s.Spawn(ctx, conv, strings.TrimPrefix(text, "start "), "child task"); err != nil {
			return "", err
		}
	case strings.HasPrefix(text, "[subagent-done first]"):
		if _, err := e.s.Spawn(ctx, conv, "second", "child task"); err != nil {
			return "", err
		}
	}
	return e.fakeEngine.Respond(ctx, conv, text)
}

// Subagent-done turns, also those of a child started in an earlier
// subagent-done turn, carry the request that admitted the chain. A child
// started by a run without a request carries none.
func TestSubagentDoneContinuationsCarryTheAdmittingRequest(t *testing.T) {
	e := &continuationEngine{fakeEngine: newFake()}
	e.s = openTest(t, e.fakeEngine, func(c *Config) { c.Engine = e })
	start(t, e.s)
	ctx := context.Background()
	if _, err := e.s.Enqueue(ctx, "root", "req-1", "start first", store.Source{Kind: "owner", Via: "local", RequestID: "req-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Enqueue(ctx, "root", "beat", "start other", store.Source{Kind: "job", ID: "j1"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		var n int
		_ = e.s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root' AND dedup_key LIKE 'completion:%' AND status='completed'`).Scan(&n)
		return n == 3
	})
	for name, want := range map[string]string{"first": "req-1", "second": "req-1", "other": ""} {
		var child string
		if err := e.s.db.QueryRow(`SELECT id FROM agents WHERE name=?`, name).Scan(&child); err != nil {
			t.Fatal(err)
		}
		if kickoff, _ := workSource(t, e.s, `conversation_id=?`, child); kickoff.OriginRequestID != want {
			t.Errorf("%s kickoff origin %q, want %q", name, kickoff.OriginRequestID, want)
		}
		if done, _ := workSource(t, e.s, `conversation_id='root' AND sender_id=?`, child); done.Kind != "subagent" || done.OriginRequestID != want {
			t.Errorf("%s done source %+v, want origin %q", name, done, want)
		}
	}
}

// A run that absorbs input of another request is no longer attributed: what
// it starts afterwards, and its own completion notice, carry no origin.
// Input of the same request keeps the attribution.
func TestSteeringAnotherRequestMakesTheRunMixed(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(withRunOrigin(ctx, "root", store.Source{RequestID: "req-1"}), "root", "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	var primary string
	if err = s.db.QueryRow(`SELECT id FROM work WHERE conversation_id=?`, child.ID).Scan(&primary); err != nil {
		t.Fatal(err)
	}
	run := withRunOrigin(ctx, child.ID, store.Source{OriginRequestID: "req-1"})
	steer := func(origin, key string) {
		t.Helper()
		if _, err := s.Send(withRunOrigin(ctx, "root", store.Source{RequestID: origin}), "root", child.ID, key, "more"); err != nil {
			t.Fatal(err)
		}
		if steered, err := s.SteerExcept(run, child.ID, "task:"+primary, func(string, string, store.Source, *FinalDelivery) error { return nil }); err != nil || !steered {
			t.Fatal(steered, err)
		}
	}
	steer("req-1", "same")
	if got, _ := workSource(t, s, `id=?`, primary); RunOrigin(run, child.ID) != "req-1" || got.OriginRequestID != "req-1" {
		t.Fatalf("same request: run origin %q, work source %+v", RunOrigin(run, child.ID), got)
	}
	steer("req-2", "other")
	if got, _ := workSource(t, s, `id=?`, primary); RunOrigin(run, child.ID) != "" || got.OriginRequestID != "" || got.Kind != "agent" {
		t.Fatalf("mixed: run origin %q, work source %+v", RunOrigin(run, child.ID), got)
	}
	grandchild, err := s.Spawn(run, child.ID, "helper", "task")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := workSource(t, s, `conversation_id=?`, grandchild.ID); got.OriginRequestID != "" {
		t.Fatalf("work started after mixing has origin %+v", got)
	}
}
