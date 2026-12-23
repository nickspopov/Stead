package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// agentFake is a fake engine whose conversations can be discarded. created
// runs after a conversation exists and before its child is admitted.
type agentFake struct {
	*fakeEngine
	created   func(id string)
	discarded []string
}

func (f *agentFake) StartAgentConversation(ctx context.Context, _ string, options AgentOptions) (string, AgentOptions, error) {
	id, err := f.StartConversation(ctx)
	if created := f.created; created != nil {
		f.created = nil
		created(id)
	}
	return id, options, err
}

func (f *agentFake) DiscardAgentConversation(_ context.Context, id string) error {
	f.discarded = append(f.discarded, id)
	return nil
}

func openAgentFake(t *testing.T, change func(*Config)) (*Service, *agentFake) {
	f := &agentFake{fakeEngine: newFake()}
	return openTest(t, f.fakeEngine, func(c *Config) { c.Engine = f; change(c) }), f
}

func TestRefusedSpawnCreatesNoConversation(t *testing.T) {
	ctx := context.Background()
	s, f := openAgentFake(t, func(c *Config) { c.MaxDepth = 1; c.MaxAgents = 2 })
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(parent, why string) {
		t.Helper()
		before := f.seq
		if _, err := s.Spawn(ctx, parent, "refused", "no"); err == nil || !strings.Contains(err.Error(), why) || f.seq != before {
			t.Fatalf("%s: error %v, conversations created %d", why, err, f.seq-before)
		}
	}
	refused(child.ID, "maximum subagent depth")
	s.cfg.MaxDepth = 2
	if err = s.Cancel(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	refused(child.ID, "parent cancelled")
	if _, err = s.Spawn(ctx, "root", "second", "synthetic"); err != nil {
		t.Fatal(err)
	}
	refused("root", "maximum agent count")
	if len(f.discarded) != 0 {
		t.Fatalf("discarded %v", f.discarded)
	}
}

// What refuses a child after its conversation was created discards it.
func TestSpawnRefusedAtAdmissionDiscardsConversation(t *testing.T) {
	for _, why := range []string{"count", "cancelled parent", "same name", "context ended"} {
		t.Run(why, func(t *testing.T) {
			s, f := openAgentFake(t, func(c *Config) { c.MaxAgents = 2 })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			parent, err := s.Spawn(ctx, "root", "parent", "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			if why != "count" {
				s.cfg.MaxAgents = 10
			}
			var created string
			f.created = func(id string) {
				created = id
				switch why {
				case "count":
					_, err = s.Spawn(ctx, "root", "faster", "synthetic")
				case "cancelled parent":
					err = s.Cancel(ctx, "root", parent.ID)
				case "same name":
					_, err = s.Spawn(ctx, parent.ID, "late", "synthetic")
				case "context ended":
					cancel()
				}
				if err != nil {
					t.Error(err)
				}
			}
			if _, err = s.Spawn(ctx, parent.ID, "late", "synthetic"); err == nil {
				t.Fatal("admitted")
			}
			if created == "" || !slices.Equal(f.discarded, []string{created}) {
				t.Fatalf("created %q, discarded %v", created, f.discarded)
			}
			if _, child, err := s.Parent(context.Background(), created); err != nil || child {
				t.Fatalf("child %v %v", child, err)
			}
		})
	}
}

// A failed commit may still have admitted the child; its conversation stays.
func TestSpawnNeverDiscardsAnAdmittedChild(t *testing.T) {
	s, f := openAgentFake(t, func(*Config) {})
	child, err := s.Spawn(context.Background(), "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	s.discardUnadmitted(context.Background(), child.ID)
	if len(f.discarded) != 0 {
		t.Fatalf("discarded %v", f.discarded)
	}
}

// Until its child is admitted a conversation is listed like any other. Input
// that reached it meanwhile keeps it.
func TestSpawnNeverDiscardsAConversationWithWork(t *testing.T) {
	s, f := openAgentFake(t, func(*Config) {})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.created = func(id string) {
		if _, err := s.Enqueue(ctx, id, "owner", "hello", store.Source{}); err != nil {
			t.Error(err)
		}
		cancel()
	}
	if _, err := s.Spawn(ctx, "root", "late", "synthetic"); err == nil {
		t.Fatal("admitted")
	}
	if len(f.discarded) != 0 {
		t.Fatalf("discarded %v", f.discarded)
	}
}

// A worker can fail to read its receipt after its conversation was deleted.
func TestLateReceiptFailureKeepsTheTombstone(t *testing.T) {
	ctx := context.Background()
	s, _ := openAgentFake(t, func(c *Config) {
		c.DeleteConversation = func(context.Context, string) error { return nil }
	})
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claimLane(ctx, false)
	if err != nil || w.conv != child.ID {
		t.Fatalf("claimed %+v %v", w, err)
	}
	if err = s.Delete(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.deferReceipt(ctx, w, errors.New("synthetic")); err != nil {
		t.Fatal(err)
	}
	if err = s.RequireActive(ctx, child.ID); !errors.Is(err, ErrRecipientCancelled) {
		t.Fatalf("deleted child is active again: %v", err)
	}
}
