package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestConversationStopFencesOldWorkButAllowsLaterTurnAndSchedules(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	old, err := s.Enqueue(ctx, "root", "old", "synthetic", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.Schedule(ctx, JobSpec{Name: "future", Kind: "heartbeat", Prompt: "future check", ConversationID: "root", Interval: time.Hour, Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CancelConversation(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	admission, err := s.Admission(ctx, old.ID)
	if err != nil || admission.Status != "cancelled" {
		t.Fatalf("old work %+v %v", admission, err)
	}
	later, err := s.Enqueue(ctx, "root", "new", "new explicit turn", store.Source{})
	if err != nil || later.Status != "pending" {
		t.Fatalf("later work blocked %+v %v", later, err)
	}
	jobs, err := s.Jobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].ID != job.ID || !jobs[0].Enabled {
		t.Fatalf("future job lost %+v %v", jobs, err)
	}
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, child.ID, "stale-completion", "discard", store.Source{}); !errors.Is(err, ErrRecipientCancelled) {
		t.Fatalf("not terminal recipient rejection: %v", err)
	}
}
