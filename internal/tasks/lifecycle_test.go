package tasks

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestAgentRenameDeleteTombstoneAndCleanupRetry(t *testing.T) {
	ctx := context.Background()
	cleanup := []string{}
	fail := true
	s := openTest(t, newFake(), func(config *Config) {
		config.DeleteConversation = func(_ context.Context, id string) error {
			cleanup = append(cleanup, id)
			if fail {
				return errors.New("cleanup failed")
			}
			return nil
		}
	})
	child, err := s.Spawn(ctx, "root", "first", "private prompt")
	if err != nil {
		t.Fatal(err)
	}
	nested, err := s.Spawn(ctx, child.ID, "nested", "private nested")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := s.Spawn(ctx, "root", "second", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Rename(ctx, "root", child.ID, "second"); err == nil {
		t.Fatal("duplicate sibling name accepted")
	}
	renamed, err := s.Rename(ctx, child.ID, "", "renamed")
	if err != nil || renamed.Name != "renamed" {
		t.Fatalf("self rename %+v %v", renamed, err)
	}
	if _, err = s.Rename(ctx, "unrelated", child.ID, "no"); err == nil {
		t.Fatal("foreign rename accepted")
	}
	if err = s.Delete(ctx, "root", child.ID); err == nil {
		t.Fatal("cleanup failure hidden")
	}
	if len(cleanup) != 2 {
		t.Fatalf("subtree cleanup %+v", cleanup)
	}
	for _, id := range []string{child.ID, nested.ID} {
		if err = s.RequireActive(ctx, id); !errors.Is(err, ErrRecipientCancelled) {
			t.Fatalf("deleted child admitted %s %v", id, err)
		}
		if _, err = s.Observe(ctx, "root", id); err == nil {
			t.Fatal("deleted content observed")
		}
		if _, err = s.Enqueue(ctx, id, "late", "no", store.Source{}); !errors.Is(err, ErrRecipientCancelled) {
			t.Fatalf("deleted host wake %v", err)
		}
		var work, jobs int
		if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=? OR sender_id=?`, id, id).Scan(&work); err != nil {
			t.Fatal(err)
		}
		if err = s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE conversation_id=?`, id).Scan(&jobs); err != nil {
			t.Fatal(err)
		}
		if work != 0 || jobs != 0 {
			t.Fatal("child content retained")
		}
	}
	if _, err = s.Send(ctx, sibling.ID, child.ID, "late", "no"); err == nil {
		t.Fatal("deleted child message accepted")
	}
	if _, err = s.Spawn(ctx, child.ID, "late", "no"); err == nil {
		t.Fatal("deleted parent spawned")
	}
	fail = false
	if err = s.Delete(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.RequireActive(ctx, sibling.ID); err != nil {
		t.Fatal("sibling deleted")
	}
}

func TestDeleteKeepsUnsettledParentNotice(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(config *Config) {
		config.DeleteConversation = func(context.Context, string) error { return nil }
	})
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range [][]string{{"pending-notice", "completion:a", "pending"}, {"running-notice", "completion:b", "running"}, {"settled-notice", "completion:c", "completed"}, {"undelivered-notice", "completion:d", "failed"}, {"message", "a2a", "pending"}} {
		if _, err = s.db.Exec(`INSERT INTO work(id,sender_id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns) VALUES(?,?,'root',?,'notice',?,1,1)`, row[0], child.ID, row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.db.Exec(`UPDATE work SET kind=CASE id WHEN 'message' THEN 'a2a' ELSE kind END,delivery_status=CASE id WHEN 'undelivered-notice' THEN 'pending' ELSE '' END`); err != nil {
		t.Fatal(err)
	}
	if err = s.Delete(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT id FROM work WHERE sender_id=? ORDER BY id`, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	kept := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
	}
	if strings.Join(kept, ",") != "pending-notice,running-notice,undelivered-notice" {
		t.Fatalf("kept sent work %v", kept)
	}
	var own int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=?`, child.ID).Scan(&own); err != nil || own != 0 {
		t.Fatalf("child work retained %d %v", own, err)
	}
}

func TestBroadcastPartialReceiptsLimitsAndCollectTargets(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	first, err := s.Spawn(ctx, "root", "first", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Spawn(ctx, "root", "second", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, "root", second.ID); err != nil {
		t.Fatal(err)
	}
	receipts, err := s.Broadcast(ctx, "root", "broadcast", "hello", func(recipient Agent) string { return "to " + recipient.Name + ": hello" })
	if err != nil || len(receipts) != 2 {
		t.Fatalf("broadcast %+v %v", receipts, err)
	}
	successes, failures := 0, 0
	for _, receipt := range receipts {
		if receipt.Admission != nil {
			successes++
		} else if receipt.Error != "" {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("partial results %+v", receipts)
	}
	var mode, prompt string
	if err = s.db.QueryRow(`SELECT delivery_mode,prompt FROM work WHERE dedup_key='broadcast'`).Scan(&mode, &prompt); err != nil || mode != "steer" || prompt != "to first: hello" {
		t.Fatalf("default steer or rendered text %q %q %v", mode, prompt, err)
	}
	if _, err = s.Send(ctx, "root", first.ID, "oversize", strings.Repeat("x", 16*1024+1)); err == nil {
		t.Fatal("oversize message accepted")
	}
	selected, err := s.CollectTargets(ctx, "root", []string{first.Name, first.ID}, 0)
	if err != nil || len(selected) != 1 || selected[0].ID != first.ID {
		t.Fatalf("filtered collect %+v %v", selected, err)
	}
	if _, err = s.CollectTargets(ctx, "root", []string{"unrelated"}, 0); err == nil {
		t.Fatal("foreign target accepted")
	}
	if _, err = s.CollectTargets(ctx, "root", nil, 31*time.Second); err == nil {
		t.Fatal("unbounded wait accepted")
	}
	// A task-owned caller must yield instead of occupying the worker its child needs.
	s.mu.Lock()
	s.active["synthetic-worker"] = execution{conv: first.ID}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.active, "synthetic-worker"); s.mu.Unlock() }()
	if _, err = s.CollectTargets(ctx, first.ID, nil, time.Millisecond); err == nil {
		t.Fatal("worker-owned blocking collect accepted")
	}
}

func TestExternalParentBoundedCollectWaitDoesNotConsumeOnlyWorker(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(config *Config) { config.Workers = 1 })
	child, err := s.Spawn(ctx, "external-root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	collected, err := s.CollectTargets(ctx, "external-root", []string{child.ID}, time.Second)
	if err != nil || len(collected) != 1 || collected[0].Status != "completed" {
		t.Fatalf("bounded collect %+v %v", collected, err)
	}
}

func TestConcurrentAgentDeletesSerializeCleanupAndPreserveTombstone(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var active, peak atomic.Int32
	s := openTest(t, newFake(), func(config *Config) {
		config.DeleteConversation = func(context.Context, string) error {
			running := active.Add(1)
			defer active.Add(-1)
			if running > peak.Load() {
				peak.Store(running)
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return nil
		}
	})
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errors <- s.Delete(ctx, "root", child.ID) }()
	<-entered
	go func() { defer wg.Done(); errors <- s.Delete(ctx, "root", child.ID) }()
	close(release)
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if peak.Load() != 1 {
		t.Fatalf("concurrent cleanup callbacks %d", peak.Load())
	}
	if err = s.RequireActive(ctx, child.ID); err == nil {
		t.Fatal("deleted child reopened")
	}
}
