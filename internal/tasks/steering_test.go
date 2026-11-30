package tasks

import (
	"context"
	"testing"
	"time"
)

func TestHeartbeatDeliveryModesPersistAndSnapshot(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	spec := JobSpec{Name: "heartbeat", Kind: "heartbeat", Prompt: "synthetic", ConversationID: "root", Interval: time.Hour, Timezone: "UTC", At: time.Now()}
	defaultSpec := spec
	defaultSpec.Interval = 0
	defaults, err := normalizeSpec(defaultSpec)
	if err != nil || defaults.Interval != 5*time.Minute {
		t.Fatalf("heartbeat interval default %+v %v", defaults, err)
	}
	defaultSteer, err := s.Schedule(ctx, spec)
	if err != nil || defaultSteer.DeliveryMode != "steer" {
		t.Fatalf("new heartbeat default %+v %v", defaultSteer, err)
	}
	spec.DeliveryMode = "follow_up"
	follow, err := s.Schedule(ctx, spec)
	if err != nil || follow.DeliveryMode != "follow_up" {
		t.Fatalf("default %+v %v", follow, err)
	}
	spec.Name = "steering"
	spec.DeliveryMode = "steer"
	steering, err := s.Schedule(ctx, spec)
	if err != nil || steering.DeliveryMode != "steer" {
		t.Fatalf("steer %+v %v", steering, err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err = s.db.QueryRow(`SELECT delivery_mode FROM work WHERE job_id=?`, steering.ID).Scan(&mode); err != nil || mode != "steer" {
		t.Fatalf("snapshot %q %v", mode, err)
	}
	spec.DeliveryMode = "follow_up"
	if _, err = s.UpdateJob(ctx, steering.ID, spec); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT delivery_mode FROM work WHERE job_id=?`, steering.ID).Scan(&mode); err != nil || mode != "steer" {
		t.Fatal("job edit mutated admitted occurrence")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	jobs, err := reopened.Jobs(ctx)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("reopen %+v %v", jobs, err)
	}
	for _, job := range jobs {
		want := "follow_up"
		if job.ID == defaultSteer.ID {
			want = "steer"
		}
		if job.DeliveryMode != want {
			t.Fatalf("mode not persisted %+v", job)
		}
	}
	spec.DeliveryMode = "unknown"
	if _, err = reopened.Schedule(ctx, spec); err == nil {
		t.Fatal("invalid mode accepted")
	}
	spec.DeliveryMode = "steer"
	spec.Kind = "interval"
	if _, err = reopened.Schedule(ctx, spec); err == nil {
		t.Fatal("non-heartbeat steering accepted")
	}
}

func TestUserHeartbeatIsolatedFromAgentSchedules(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	spec := JobSpec{Name: "user heartbeat", Kind: "heartbeat", Prompt: "synthetic", ConversationID: "root", Interval: time.Hour, Timezone: "UTC", At: time.Now(), Source: "user"}
	user, err := s.Schedule(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Name = "agent first"
	spec.Source = "agent"
	first, err := s.Schedule(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Name = "agent second"
	if _, err = s.Schedule(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err = s.PauseJob(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.AgentJobs(ctx, "root")
	if err != nil || len(jobs) != 2 {
		t.Fatalf("agent scope %+v %v", jobs, err)
	}
	for _, job := range jobs {
		if job.Source != "agent" || job.ID == user.ID {
			t.Fatal("user heartbeat leaked")
		}
		if job.ID == first.ID && job.Enabled {
			t.Fatal("paused entry hidden/lost")
		}
	}
	if err = s.AuthorizeJob(ctx, "root", user.ID); err == nil {
		t.Fatal("agent may mutate user heartbeat")
	}
	if err = s.AuthorizeJob(ctx, "other", first.ID); err == nil {
		t.Fatal("foreign conversation may mutate schedule")
	}
	occurrences, err := s.Occurrences(ctx, user.ID)
	if err != nil || len(occurrences) != 1 {
		t.Fatalf("user occurrence %+v %v", occurrences, err)
	}
	if err = s.AuthorizeOccurrence(ctx, "root", occurrences[0].ID); err == nil {
		t.Fatal("agent may cancel user occurrence")
	}
	spec.Source = "user"
	if _, err = s.UpdateJob(ctx, first.ID, spec); err == nil {
		t.Fatal("schedule source changed")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	jobs, err = reopened.AgentJobs(ctx, "root")
	if err != nil || len(jobs) != 2 {
		t.Fatalf("scope lost on restart %+v %v", jobs, err)
	}
	if err = reopened.AuthorizeJob(ctx, "root", user.ID); err == nil {
		t.Fatal("user scope lost on restart")
	}
}
