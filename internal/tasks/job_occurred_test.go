package tasks

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestJobOccurredReportsAdmissionAndFinish(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var seen []Occurrence
	s := openTest(t, newFake(), func(c *Config) {
		c.JobOccurred = func(_ context.Context, o Occurrence) { mu.Lock(); seen = append(seen, o); mu.Unlock() }
	})
	now := time.Now()
	j, err := s.Schedule(ctx, JobSpec{Name: "hook", Prompt: "one", At: now, Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0].JobID != j.ID || seen[0].ID != w.id || seen[0].Status != "pending" || seen[1].ID != w.id || seen[1].Status != "completed" || seen[0].ConversationID != j.ConversationID {
		t.Fatalf("occurrence events %+v", seen)
	}
}

// Each failed occurrence gets the next position of its conversation; other
// outcomes and work without a job get none.
func TestFailedJobPositions(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	occur := func(conversation string, failure error) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO work(id,conversation_id,job_id,prompt,status,scheduled_ns,created_ns) VALUES(?1,?2,?3,'p','running',0,0)`, id(), conversation, "job"); err != nil {
			t.Fatal(err)
		}
		var w work
		if err := s.db.QueryRow(`SELECT id,conversation_id,job_id,kind FROM work WHERE status='running'`).Scan(&w.id, &w.conv, &w.jobID, &w.kind); err != nil {
			t.Fatal(err)
		}
		s.finish(ctx, w, "", failure, false)
	}
	occur("a", nil)
	occur("a", errors.New("one"))
	occur("a", errors.New("two"))
	occur("b", errors.New("one"))
	occur("a", nil)
	all, err := s.FailedJobs(ctx, "")
	if err != nil || len(all) != 2 || all["a"] != 2 || all["b"] != 1 {
		t.Fatalf("positions %v, %v", all, err)
	}
	if one, err := s.FailedJobs(ctx, "b"); err != nil || len(one) != 1 || one["b"] != 1 {
		t.Fatalf("one conversation %v, %v", one, err)
	}
}
