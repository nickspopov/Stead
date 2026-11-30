package tasks

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestHostEventEmptyAnswerIsNotDelivered(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	delivered := map[string]string{}
	s := openTest(t, newFake(), func(cfg *Config) {
		cfg.ResolveDestination = func(_ context.Context, conv string) (string, error) { return conv, nil }
		cfg.Deliver = func(_ context.Context, d Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			delivered[d.ID] = d.Text
			return nil
		}
	})
	event, err := s.Enqueue(ctx, "root", "bash-done-1", "silent", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.Enqueue(ctx, "root", "local:request-1", "silent", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.Schedule(ctx, JobSpec{Name: "quiet", Prompt: "silent", ConversationID: "root", Destination: "root", Timezone: "UTC", At: time.Now(), MissedPolicy: "run_once", OverlapPolicy: "skip", DSTPolicy: "cron_standard"})
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	eventually(t, func() bool {
		mu.Lock()
		_, ownerDelivered := delivered[owner.ID]
		mu.Unlock()
		occurrences, occurrenceErr := s.Occurrences(ctx, job.ID)
		eventDone, eventErr := s.Admission(ctx, event.ID)
		return ownerDelivered && occurrenceErr == nil && len(occurrences) == 1 && occurrences[0].Status == "completed" && eventErr == nil && eventDone.Status == "completed"
	})
	var status string
	if err = s.db.QueryRow(`SELECT delivery_status FROM work WHERE job_id=?`, job.ID).Scan(&status); err != nil || status != "" {
		t.Fatalf("empty job answer queued for delivery: %q %v", status, err)
	}
	if err = s.db.QueryRow(`SELECT delivery_status FROM work WHERE id=?`, event.ID).Scan(&status); err != nil || status != "" {
		t.Fatalf("empty host-event answer queued for delivery: %q %v", status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 1 {
		t.Fatalf("only the owner turn may deliver: %+v", delivered)
	}
}

func TestHostEventTextIsNotDeliveredButFailuresAre(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	delivered := map[string]Delivery{}
	f := newFake()
	stopped := map[string]bool{}
	f.stop = func(key string) bool { mu.Lock(); defer mu.Unlock(); return stopped[key] }
	s := openTest(t, f, func(cfg *Config) {
		cfg.ResolveDestination = func(_ context.Context, conv string) (string, error) { return conv, nil }
		cfg.Deliver = func(_ context.Context, d Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			delivered[d.ID] = d
			return nil
		}
	})
	enqueue := func(key, prompt string) string {
		a, err := s.Enqueue(ctx, "root", key, prompt, store.Source{})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	narration := enqueue("bash-done-1", "narration")
	// A host-event answer that merely quotes a stop note is still not posted.
	quoted := enqueue("bash-done-3", testStopNote)
	failed := enqueue("bash-done-2", "fail")
	stop := enqueue("subagent-done-1", "partial work")
	owner := enqueue("local:request-1", "question")
	mu.Lock()
	stopped["task:"+stop] = true
	mu.Unlock()
	job, err := s.Schedule(ctx, JobSpec{Name: "talk", Prompt: "report", ConversationID: "root", Destination: "root", Timezone: "UTC", At: time.Now(), MissedPolicy: "run_once", OverlapPolicy: "skip", DSTPolicy: "cron_standard"})
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	eventually(t, func() bool {
		occurrences, occurrenceErr := s.Occurrences(ctx, job.ID)
		a, aErr := s.Admission(ctx, narration)
		b, bErr := s.Admission(ctx, quoted)
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 3 && occurrenceErr == nil && len(occurrences) == 1 && occurrences[0].Status == "completed" && aErr == nil && a.Status == "completed" && bErr == nil && b.Status == "completed"
	})
	mu.Lock()
	defer mu.Unlock()
	if d := delivered[owner]; d.Text != "answer:question" {
		t.Fatalf("owner turn delivery: %+v", d)
	}
	if d := delivered[failed]; d.Error != "provider failed" {
		t.Fatalf("failure notice: %+v", d)
	}
	if d := delivered[stop]; d.Text != testStopNote {
		t.Fatalf("host stop notice: %+v", d)
	}
	for _, id := range []string{narration, quoted} {
		var status string
		if err = s.db.QueryRow(`SELECT delivery_status FROM work WHERE id=?`, id).Scan(&status); err != nil || status != "" {
			t.Fatalf("host-event answer queued for delivery: %q %v", status, err)
		}
	}
	var status string
	if err = s.db.QueryRow(`SELECT delivery_status FROM work WHERE job_id=?`, job.ID).Scan(&status); err != nil || status != "" {
		t.Fatalf("job answer queued for delivery: %q %v", status, err)
	}
}

// A child stopped by the host has no transport; its parent gets the full final.
func TestChildHostStopKeepsFullTextForParent(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.stopAll()
	s := openTest(t, f, nil)
	if _, err := s.Spawn(ctx, "root-conv", "worker", "partial work"); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	var prompt string
	if err = s.db.QueryRow(`SELECT prompt FROM work WHERE conversation_id='root-conv'`).Scan(&prompt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "answer:partial work") {
		t.Fatalf("parent notice lost the child's final text: %q", prompt)
	}
}

func TestEmptyChildUpdateDoesNotWakeParent(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	child, err := s.Spawn(ctx, "root", "quiet", "silent")
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	eventually(t, func() bool {
		var n int
		return s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root' AND dedup_key LIKE 'completion:%'`).Scan(&n) == nil && n == 1
	})
	event, err := s.Enqueue(ctx, child.ID, "bash-done-child", "silent", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		var notified int
		return s.db.QueryRow(`SELECT notified FROM work WHERE id=?`, event.ID).Scan(&notified) == nil && notified == 1
	})
	var notices int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root' AND dedup_key LIKE 'completion:%'`).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("empty child update woke the parent: notices=%d %v", notices, err)
	}
}
