package tasks

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestScheduleWithIDIsIdempotentAndAdmitsOnlyNewJobs(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	spec := JobSpec{Name: "beat", Prompt: "synthetic", Kind: "heartbeat", ConversationID: "res", Timezone: "UTC", Interval: time.Hour, MissedPolicy: "skip", Source: "user"}
	count := func() (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	refused := errors.New("refused")
	admits := 0
	admit := func() error { admits++; return nil }
	if _, err := s.ScheduleWithID(ctx, "j-1", spec, func() error { return refused }); !errors.Is(err, refused) || count() != 0 {
		t.Fatalf("refused admission: %v, %d jobs", err, count())
	}
	before := time.Now()
	if created, err := s.ScheduleWithID(ctx, "j-1", spec, admit); err != nil || !created || admits != 1 {
		t.Fatalf("create: %t %v %d", created, err, admits)
	}
	if next := nextOf(t, s, "j-1"); next.Before(before.Add(time.Hour)) {
		t.Fatalf("first occurrence due before one interval: %v", next)
	}
	other := spec
	other.Prompt = "another"
	if _, err := s.ScheduleWithID(ctx, "j-1", other, admit); !errors.Is(err, ErrJobConflict) {
		t.Fatalf("other payload: %v", err)
	}
	// A retry finds the job across a restart without asking for admission.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	s = reopened
	if created, err := s.ScheduleWithID(ctx, "j-1", spec, func() error { return refused }); err != nil || created || count() != 1 {
		t.Fatalf("retry: %t %v, %d jobs", created, err, count())
	}
}
