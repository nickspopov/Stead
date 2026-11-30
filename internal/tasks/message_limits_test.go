package tasks

import (
	"context"
	"errors"
	"testing"
)

func TestA2AQueueAndRateBackpressureDedupDoesNotConsumeQuota(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), func(c *Config) { c.MaxPendingMessages = 1; c.MessageRateLimit = 2 })
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	// Spawn work is also from parent but not A2A (no dedup key); exclude it.
	if _, err = s.db.Exec(`UPDATE work SET status='completed'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO work(id,sender_id,conversation_id,dedup_key,prompt,status,scheduled_ns,created_ns) VALUES('host-notice','other',?,'completion:old','host completion','pending',1,1)`, child.ID); err != nil {
		t.Fatal(err)
	}
	first, err := s.Send(ctx, "root", child.ID, "one", "first")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.Send(ctx, "root", child.ID, "one", "first")
	if err != nil || retry.ID != first.ID {
		t.Fatal("dedup retry was backpressured")
	}
	if _, err = s.Send(ctx, "root", child.ID, "completion:evil", "bypass"); !errors.Is(err, ErrMessageQueueFull) {
		t.Fatalf("client prefix bypassed quota %v", err)
	}
	if _, err = s.Send(ctx, "root", child.ID, "two", "second"); !errors.Is(err, ErrMessageQueueFull) {
		t.Fatalf("queue limit %v", err)
	}
	if _, err = s.db.Exec(`UPDATE work SET status='completed' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.Send(ctx, "root", child.ID, "two", "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE work SET status='completed' WHERE id=?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "root", child.ID, "three", "third"); !errors.Is(err, ErrMessageRateLimited) {
		t.Fatalf("rate limit %v", err)
	}
	if _, err = s.db.Exec(`UPDATE work SET created_ns=1 WHERE sender_id='root'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "root", child.ID, "three", "third"); err != nil {
		t.Fatal("rate window never released", err)
	}
}
