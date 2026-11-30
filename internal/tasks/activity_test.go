package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

func TestActivityUsesExecutionTimesNotQueueAge(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	admission, err := s.Enqueue(ctx, "root", "activity", "synthetic", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE work SET created_ns=1 WHERE id=?`, admission.ID); err != nil {
		t.Fatal(err)
	}
	activity, elapsed, err := s.Activity(ctx, "root")
	if err != nil || activity != "pending" || elapsed != 0 {
		t.Fatalf("queueage misreported %q %f %v", activity, elapsed, err)
	}
	claimed, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	activity, elapsed, err = s.Activity(ctx, "root")
	if err != nil || activity != "model run" || elapsed < 0 || elapsed > 1 {
		t.Fatalf("active %q %f %v", activity, elapsed, err)
	}
	if err = s.requeueBusy(ctx, claimed); err != nil {
		t.Fatal(err)
	}
	_, elapsed, err = s.Activity(ctx, "root")
	if err != nil || elapsed != 0 {
		t.Fatalf("busyattempt became run duration %f %v", elapsed, err)
	}
	if _, err = s.db.Exec(`UPDATE work SET available_ns=0,started_ns=?,finished_ns=?,status='completed' WHERE id=?`, int64(time.Second), int64(3*time.Second), admission.ID); err != nil {
		t.Fatal(err)
	}
	activity, elapsed, err = s.Activity(ctx, "root")
	if err != nil || activity != "completed" || elapsed != 2 {
		t.Fatalf("terminal %q %f %v", activity, elapsed, err)
	}
}
