package tasks

import (
	"context"
	"testing"
)

func TestSubagentConfiguredDepthAndCountLimits(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(c *Config) { c.MaxDepth = 2; c.MaxAgents = 3 })
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := s.Spawn(ctx, child.ID, "nested", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spawn(ctx, nested.ID, "too-deep", "no"); err == nil {
		t.Fatal("depth limit ignored")
	}
	if _, err = s.Spawn(ctx, "root", "sibling", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spawn(ctx, "root", "over-count", "no"); err == nil {
		t.Fatal("count limit ignored")
	}
}

// MaxAgents limits the subagents that work at the same time, not all that were
// ever started.
func TestAgentCountLimitIgnoresAgentsWithoutWork(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, status, work, deferred string
		counts                       bool
	}{
		{"queued", "pending", "pending", "", true},
		{"running", "running", "running", "", true},
		{"answer awaited", "running", "awaiting_response", "", true},
		{"waiting for its own work", "completed", "completed", "work", true},
		{"running after an earlier input was settled", "completed", "running", "", true},
		{"queued before a restart", "interrupted", "pending", "", true},
		{"job due after it finished", "completed", "pending", "", true},
		{"completed", "completed", "completed", "", false},
		{"failed", "failed", "failed", "", false},
		{"interrupted", "interrupted", "interrupted", "", false},
		{"cancelled", "cancelled", "cancelled", "", false},
		{"cancelled, turn ending", "cancelled", "cancelling", "", false},
		{"deleted", "deleted", "", "", false},
		{"queue stopped", "pending", "cancelled", "", false},
		{"turn stopped", "running", "cancelled", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTest(t, newFake(), func(c *Config) { c.MaxAgents = 1 })
			if _, err := s.db.Exec(`INSERT INTO agents(id,parent_id,name,status,deferred_work) VALUES('earlier','root','earlier',?,?)`, tc.status, tc.deferred); err != nil {
				t.Fatal(err)
			}
			if tc.work != "" {
				if _, err := s.db.Exec(`INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns) VALUES('w','earlier','synthetic',?,1,1)`, tc.work); err != nil {
					t.Fatal(err)
				}
			}
			_, err := s.Spawn(ctx, "root", "next", "synthetic")
			if tc.counts != (err != nil) || err != nil && err.Error() != "tasks: maximum agent count reached" {
				t.Fatalf("counts %v, spawn %v", tc.counts, err)
			}
		})
	}
}

// A finished child that gets a message works again: it is never refused for the
// limit, and it counts until it is done.
func TestFollowUpToAFinishedChildCountsAgain(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(c *Config) { c.MaxAgents = 1 })
	first, err := s.Spawn(ctx, "root", "first", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil || w.conv != first.ID {
		t.Fatalf("claimed %+v %v", w, err)
	}
	s.finish(ctx, w, "done", nil, false)
	if _, err = s.Spawn(ctx, "root", "second", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "root", first.ID, "again", "more"); err != nil {
		t.Fatalf("follow-up at the limit: %v", err)
	}
	s.cfg.MaxAgents = 2
	if _, err = s.Spawn(ctx, "root", "third", "synthetic"); err == nil || err.Error() != "tasks: maximum agent count reached" {
		t.Fatalf("the resumed child does not count: %v", err)
	}
}
