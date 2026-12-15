package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestResidentHeartbeatIsSkipPolicyWithoutDestination(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	resident, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	root, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	e := archiveEngine(t, db, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls.Add(1)
		return provider.Result{Text: "ok"}, nil
	}))
	defer e.Close()
	e.Tasks, err = tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, ResidentEpoch: e.ResidentEpochAt, Workers: 1, PollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Tasks.Close()
	schedule := func(conversation, method, args string) (tasks.Job, error) {
		// Both runs answer a Slack-routed input, so a default destination is inherited.
		runCtx := tasks.WithRunDestination(ctx, conversation, conversation)
		raw, err := e.taskCapability(runCtx, conversation, method, json.RawMessage(args))
		var job tasks.Job
		if err == nil {
			err = json.Unmarshal(raw, &job)
		}
		return job, err
	}
	// Two hours of sleep or downtime before the first poll.
	past := time.Now().Add(-2*time.Hour - time.Minute).UTC().Format(time.RFC3339)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	beat, err := schedule(resident, "jobs.schedule", `{"name":"pulse","prompt":"synthetic","kind":"heartbeat","interval_seconds":3600,"at":"`+past+`"}`)
	if err != nil || beat.MissedPolicy != "skip" || beat.Destination != "" {
		t.Fatalf("resident heartbeat %+v %v", beat, err)
	}
	if _, err = schedule(resident, "jobs.schedule", `{"name":"posted","prompt":"synthetic","kind":"heartbeat","destination":"`+resident+`"}`); err == nil || !strings.Contains(err.Error(), "no destination") {
		t.Fatalf("explicit destination: %v", err)
	}
	promise, err := schedule(resident, "jobs.schedule", `{"name":"promise","prompt":"synthetic","at":"`+future+`"}`)
	if err != nil || promise.MissedPolicy != "run_once" || promise.Destination != resident {
		t.Fatalf("resident once job %+v %v", promise, err)
	}
	ordinary, err := schedule(root, "jobs.schedule", `{"name":"pulse","prompt":"synthetic","kind":"heartbeat","at":"`+future+`"}`)
	if err != nil || ordinary.MissedPolicy != "run_once" || ordinary.Destination != root {
		t.Fatalf("ordinary heartbeat %+v %v", ordinary, err)
	}
	if _, err = schedule(resident, "jobs.update", fmt.Sprintf(`{"job_id":%q,"name":"pulse","prompt":"synthetic","kind":"heartbeat"}`, promise.ID)); err == nil || !strings.Contains(err.Error(), "has a destination") {
		t.Fatalf("update of a job with a destination to a heartbeat: %v", err)
	}
	quiet, err := schedule(resident, "jobs.schedule", `{"name":"quiet","prompt":"synthetic","kind":"heartbeat","at":"`+future+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := schedule(resident, "jobs.update", fmt.Sprintf(`{"job_id":%q,"name":"quiet","prompt":"synthetic","kind":"heartbeat","interval_seconds":3600,"at":%q}`, quiet.ID, past))
	if err != nil || updated.MissedPolicy != "skip" || updated.Destination != "" || !updated.Next.Before(time.Now()) {
		t.Fatalf("update of a resident heartbeat %+v %v", updated, err)
	}
	if _, err = schedule(resident, "jobs.update", fmt.Sprintf(`{"job_id":%q,"name":"pulse","prompt":"synthetic","kind":"heartbeat","destination":%q}`, beat.ID, resident)); err == nil {
		t.Fatal("update with explicit destination accepted")
	}

	if err = e.Tasks.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{beat.ID, updated.ID} {
		deadline := time.Now().Add(5 * time.Second)
		for {
			occurrences, err := e.Tasks.Occurrences(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(occurrences) == 1 && occurrences[0].Status == "skipped" && occurrences[0].Error == "missed occurrence skipped" {
				break
			}
			if len(occurrences) > 1 || time.Now().After(deadline) {
				t.Fatalf("occurrences of %s: %+v", id, occurrences)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if err = e.Tasks.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	history, err := db.Messages(ctx, resident)
	if err != nil || len(history) != 0 || calls.Load() != 0 {
		t.Fatalf("history %d, provider calls %d: %v", len(history), calls.Load(), err)
	}
}
