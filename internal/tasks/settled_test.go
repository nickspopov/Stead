package tasks

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestSubtreeUnsettledCoversRootWorkDescendantsAndNotices(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	check := func(want bool) {
		t.Helper()
		if got, err := s.SubtreeUnsettled(ctx, "root"); err != nil || got != want {
			t.Fatalf("unsettled=%v %v, want %v", got, err, want)
		}
	}
	check(false)
	if _, err := s.Enqueue(ctx, "root", "input-1", "hello", store.Source{Kind: "owner"}); err != nil {
		t.Fatal(err)
	}
	check(true)
	runPending(t, s)
	check(false)
	child, err := s.Spawn(ctx, "root", "child", "one")
	if err != nil {
		t.Fatal(err)
	}
	grand, err := s.Spawn(ctx, child.ID, "grand", "two")
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := s.Subtree(ctx, "root"); err != nil || !slices.Contains(ids, grand.ID) || !slices.Contains(ids, "root") || len(ids) != 3 {
		t.Fatalf("subtree %v %v", ids, err)
	}
	for i := 0; i < 2; i++ {
		check(true)
		runPending(t, s)
		check(true) // a finished subagent's notice is not admitted yet, or its wake turn is pending
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	if status, text, err := s.LastWorkError(ctx, "root"); err != nil || status != "completed" || text != "" {
		t.Fatalf("last work %q %q %v", status, text, err)
	}
}

func TestStopSubtreeCancelsOnlyWorkingAgentsAtAnyDepth(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	// More finished direct children than any listing bound.
	for i := 0; i < 300; i++ {
		if _, err := s.db.Exec(`INSERT INTO agents(id,parent_id,name,status,result) VALUES(?,?,?,'completed','done')`, fmt.Sprintf("old-%d", i), "root", fmt.Sprintf("old-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	middle, err := s.Spawn(ctx, "root", "middle", "delegate")
	if err != nil {
		t.Fatal(err)
	}
	runPending(t, s) // middle completes; its parent notice is pending
	grand, err := s.Spawn(ctx, middle.ID, "grand", "build")
	if err != nil {
		t.Fatal(err)
	}
	members, cancelled, err := s.StopSubtree(ctx, "root")
	if err != nil || len(members) != 302 || !slices.Equal(cancelled, []string{grand.ID}) {
		t.Fatalf("members %d cancelled %v %v", len(members), cancelled, err)
	}
	status := func(id string) (status, result string) {
		if err := s.db.QueryRow(`SELECT status,result FROM agents WHERE id=?`, id).Scan(&status, &result); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got, _ := status(grand.ID); got != "cancelled" {
		t.Fatalf("grandchild %s", got)
	}
	if got, result := status(middle.ID); got != "completed" || result == "" {
		t.Fatalf("finished middle changed: %s %q", got, result)
	}
	var finished int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM agents WHERE parent_id='root' AND status='completed'`).Scan(&finished); err != nil || finished != 301 {
		t.Fatalf("finished children %d %v", finished, err)
	}
	if unsettled, err := s.SubtreeUnsettled(ctx, "root"); err != nil || unsettled {
		t.Fatalf("unsettled after stop: %v %v (pending notices must be dropped)", unsettled, err)
	}
}
