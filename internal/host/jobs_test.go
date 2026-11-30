package host_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestControlJobChangesScheduleAndEmitsJobOccurred(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	hub := engine.NewHub()
	f.e.Observer = hub
	sub, _ := hub.Subscribe(0, 16)
	defer sub.Close()
	conv := f.create(t, "create-jobs", "jobs")
	job, err := f.h.Tasks.Schedule(ctx, tasks.JobSpec{Name: "nightly", Prompt: "report", ConversationID: conv, Interval: time.Hour, Timezone: "UTC", Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	state := func() tasks.Job {
		jobs, err := f.h.Tasks.Jobs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			if j.ID == job.ID {
				return j
			}
		}
		t.Fatal("job missing")
		return tasks.Job{}
	}
	for _, step := range []struct {
		request, kind      string
		enabled, cancelled bool
	}{{"pause-1", host.CommandJobPause, false, false}, {"resume-1", host.CommandJobResume, true, false}, {"cancel-1", host.CommandJobCancel, false, true}} {
		r, err := f.h.ControlJob(ctx, host.JobRequest{RequestID: step.request, Type: step.kind, JobID: job.ID})
		if err != nil || r.Status != host.ReceiptSettled || r.Type != step.kind || r.ConversationID != conv {
			t.Fatalf("%s receipt %+v err=%v", step.kind, r, err)
		}
		if j := state(); j.Enabled != step.enabled || j.Cancelled != step.cancelled {
			t.Fatalf("%s job enabled=%v cancelled=%v", step.kind, j.Enabled, j.Cancelled)
		}
	}
	if r, err := f.h.ControlJob(ctx, host.JobRequest{RequestID: "pause-1", Type: host.CommandJobPause, JobID: job.ID}); err != nil || !r.Duplicate {
		t.Fatalf("retry %+v err=%v", r, err)
	}
	if _, err = f.h.ControlJob(ctx, host.JobRequest{RequestID: "resume-2", Type: host.CommandJobResume, JobID: job.ID}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("resume of a cancelled job err=%v", err)
	}
	if _, err = f.h.ControlJob(ctx, host.JobRequest{RequestID: "pause-2", Type: host.CommandJobPause, JobID: "missing"}); !errors.Is(err, host.ErrNotFound) {
		t.Fatalf("missing job err=%v", err)
	}
	f.h.JobOccurred(ctx, tasks.Occurrence{ID: "occ-1", JobID: job.ID, ConversationID: conv, Status: "pending"})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-sub.Events():
			if e.Kind == host.EventJobOccurred && e.OccurrenceID == "occ-1" {
				if e.JobID != job.ID || e.ConversationID != conv || e.Status != "pending" {
					t.Fatalf("job event %+v", e)
				}
				return
			}
		case <-deadline:
			t.Fatal("no job.occurred event")
		}
	}
}

func TestRenameConversationLocalRootsOnly(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create-rename", "before")
	f.create(t, "create-other", "taken")
	r, err := f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-1", ConversationID: local, Name: "after"})
	if err != nil || r.Status != host.ReceiptSettled || r.Type != host.CommandRename {
		t.Fatalf("rename %+v err=%v", r, err)
	}
	if s, err := f.e.Sessions.Get(ctx, local); err != nil || s.Name != "after" {
		t.Fatalf("session %+v err=%v", s, err)
	}
	if _, err = f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-2", ConversationID: local, Name: "taken"}); !errors.Is(err, host.ErrConflict) {
		t.Fatalf("taken name err=%v", err)
	}
	if _, err = f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-3", ConversationID: local, Name: " padded"}); !errors.Is(err, host.ErrInvalid) {
		t.Fatalf("invalid name err=%v", err)
	}
	slackConversation, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.h.Tasks.Spawn(ctx, local, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, slackConversation)
	if _, err = f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-child", ConversationID: child.ID, Name: "x"}); !errors.Is(err, host.ErrReadOnly) {
		t.Fatalf("rename child err=%v", err)
	}
	if _, err = f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-slack", ConversationID: slackConversation, Name: "x"}); !errors.Is(err, host.ErrUnsupported) {
		t.Fatalf("uncatalogued Slack root err=%v", err)
	}
	legacy, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.h.RenameConversation(ctx, host.RenameRequest{RequestID: "rename-legacy", ConversationID: legacy, Name: "legacy"}); !errors.Is(err, host.ErrUnsupported) {
		t.Fatalf("uncatalogued root err=%v", err)
	}
}
