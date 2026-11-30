package tasks

import (
	"context"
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
