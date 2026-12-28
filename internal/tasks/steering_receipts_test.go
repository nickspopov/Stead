package tasks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

type steeringReceiptEngine struct {
	*fakeEngine
	receipts map[string]string
}

func (e *steeringReceiptEngine) InputReceipt(_ context.Context, key string) (string, string, error) {
	status := e.receipts[key]
	if status == "" {
		return "unknown", "", nil
	}
	return status, "authoritative final", nil
}

// RunInputKey: the fake's runs start without a key.
func (e *steeringReceiptEngine) RunInputKey(context.Context, string) (string, error) { return "", nil }

func TestSteeringReceiptRecoveryNeverReplaysCommittedHistory(t *testing.T) {
	ctx := context.Background()
	engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	job, err := s.Schedule(ctx, JobSpec{Name: "steer", Prompt: "synthetic", Kind: "heartbeat", ConversationID: "root", Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	occurrences, err := s.Occurrences(ctx, job.ID)
	if err != nil || len(occurrences) != 1 {
		t.Fatalf("occurrences %+v %v", occurrences, err)
	}
	key := "task:" + occurrences[0].ID
	// Simulate successful Store.AppendRunInput followed by process loss before
	// the task transaction committed. The pending work must not become a new run.
	engine.receipts[key] = "completed"
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	var settled []Occurrence
	s.cfg.JobOccurred = func(_ context.Context, o Occurrence) { settled = append(settled, o) }
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if err = recovered.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if len(settled) != 1 || settled[0].Status != "completed" {
		t.Fatalf("a steered occurrence was settled without an event: %+v", settled)
	}
	occurrences, err = recovered.Occurrences(ctx, job.ID)
	if err != nil || len(occurrences) != 1 || occurrences[0].Status != "completed" || occurrences[0].Result != "authoritative final" {
		t.Fatalf("recovery %+v %v", occurrences, err)
	}
	if engine.count() != 0 {
		t.Fatal("committed steering input replayed")
	}
}

func TestSteerAppendsOnceAndWaitsForRunReceipt(t *testing.T) {
	ctx := context.Background()
	engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	job, err := s.Schedule(ctx, JobSpec{Name: "steer", Prompt: "synthetic", Kind: "heartbeat", ConversationID: "root", Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	appends := 0
	appended, err := s.Steer(WithRunDestination(ctx, "root", ""), "root", func(key, text string, _ store.Source) error { appends++; engine.receipts[key] = "running"; return nil })
	if err != nil || !appended || appends != 1 {
		t.Fatalf("append %v %d %v", appended, appends, err)
	}
	appended, err = s.Steer(WithRunDestination(ctx, "root", ""), "root", func(key, text string, _ store.Source) error { appends++; return nil })
	if err != nil || appended || appends != 1 {
		t.Fatal("steering input duplicated")
	}
	if err = s.reconcileSteering(ctx, false); err != nil {
		t.Fatal(err)
	}
	occurrences, err := s.Occurrences(ctx, job.ID)
	if err != nil || occurrences[0].Status != "awaiting_response" {
		t.Fatalf("premature terminal %+v %v", occurrences, err)
	}
	engine.receipts["task:"+occurrences[0].ID] = "failed"
	if err = s.reconcileSteering(ctx, false); err != nil {
		t.Fatal(err)
	}
	occurrences, err = s.Occurrences(ctx, job.ID)
	if err != nil || occurrences[0].Status != "failed" {
		t.Fatalf("failed receipt lost %+v %v", occurrences, err)
	}
}

func TestSafePointSteersClaimedBusyWorkButExcludesOwnPrimary(t *testing.T) {
	ctx := context.Background()
	engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	job, err := s.Schedule(ctx, JobSpec{Name: "claimed", Kind: "heartbeat", ConversationID: "root", Prompt: "steer me", Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	appends := 0
	own, err := s.SteerExcept(WithRunDestination(ctx, "root", ""), "root", "task:"+claimed.id, func(key, text string, _ store.Source, _ *FinalDelivery) error { appends++; return nil })
	if err != nil || own || appends != 0 {
		t.Fatalf("primary input self-steered %v %d %v", own, appends, err)
	}
	steered, err := s.SteerExcept(WithRunDestination(ctx, "root", ""), "root", "foreground-other-input", func(key, text string, _ store.Source, _ *FinalDelivery) error {
		appends++
		engine.receipts[key] = "running"
		return nil
	})
	if err != nil || !steered || appends != 1 {
		t.Fatalf("busy claimed work missed %v %d %v", steered, appends, err)
	}
	if err = s.requeueBusy(ctx, claimed); err != nil {
		t.Fatal(err)
	}
	occurrences, err := s.Occurrences(ctx, job.ID)
	if err != nil || len(occurrences) != 1 || occurrences[0].Status != "awaiting_response" {
		t.Fatalf("worker overwrote safe-point receipt %+v %v", occurrences, err)
	}
	s.execute(ctx, claimed)
	if engine.count() != 0 {
		t.Fatal("claimed steered work dispatched again")
	}
}

func TestRuntimeSteeringSkipsMissingReceiptAndSettlesLaterWork(t *testing.T) {
	ctx := context.Background()
	engine := &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	jobs := []Job{}
	for _, name := range []string{"anomalous", "healthy"} {
		job, err := s.Schedule(ctx, JobSpec{Name: name, Prompt: name, Kind: "heartbeat", ConversationID: "root", Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
		if err != nil {
			t.Fatal(err)
		}
		if err = s.admitDue(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	appended, err := s.Steer(WithRunDestination(ctx, "root", ""), "root", func(key, text string, _ store.Source) error { engine.receipts[key] = "running"; return nil })
	if err != nil || !appended {
		t.Fatalf("append %v %v", appended, err)
	}
	occurrence := func(jobID string) Occurrence {
		occurrences, err := s.Occurrences(ctx, jobID)
		if err != nil || len(occurrences) != 1 {
			t.Fatalf("occurrences %+v %v", occurrences, err)
		}
		return occurrences[0]
	}
	anomalous, healthy := occurrence(jobs[0].ID), occurrence(jobs[1].ID)
	delete(engine.receipts, "task:"+anomalous.ID)
	engine.receipts["task:"+healthy.ID] = "completed"
	err = s.reconcileSteering(ctx, false)
	if err == nil || !strings.Contains(err.Error(), anomalous.ID) {
		t.Fatalf("missing receipt not reported with work ID: %v", err)
	}
	if got := occurrence(jobs[1].ID); got.Status != "completed" || got.Result != "authoritative final" {
		t.Fatalf("healthy work blocked %+v", got)
	}
	if got := occurrence(jobs[0].ID); got.Status != "awaiting_response" {
		t.Fatalf("anomalous work touched %+v", got)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if err = recovered.Start(ctx); err == nil || !strings.Contains(err.Error(), anomalous.ID) {
		t.Fatalf("startup did not fail closed: %v", err)
	}
	if engine.count() != 0 {
		t.Fatal("steered work replayed")
	}
}

func TestUnreadableReceiptDoesNotHoldLaterSteering(t *testing.T) {
	ctx := context.Background()
	s, engine := openUnreadable(t)
	for i, id := range []string{"first", "second"} {
		if _, err := s.db.Exec(`INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,delivery_mode) VALUES(?,'root','','awaiting_response',0,?,'steer')`, id, i+1); err != nil {
			t.Fatal(err)
		}
		engine.stored["task:"+id] = true
	}
	engine.unreadable = "first"
	if err := s.reconcileSteering(ctx, false); err == nil {
		t.Fatal("unreadable receipt not reported")
	}
	if err := s.reconcileSteering(ctx, false); err != nil {
		t.Fatal(err)
	}
	var first, second string
	if err := s.db.QueryRow(`SELECT (SELECT status FROM work WHERE id='first'),(SELECT status FROM work WHERE id='second')`).Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	if first != "awaiting_response" || second != "failed" {
		t.Fatalf("first %s, second %s", first, second)
	}
}

type failureNoteEngine struct {
	*steeringReceiptEngine
	notes map[string]string
}

func (e *failureNoteEngine) FailureNote(_ context.Context, key string) (string, error) {
	return e.notes[key], nil
}

func TestFailedSteeredInputNamesFailureStage(t *testing.T) {
	ctx := context.Background()
	engine := &failureNoteEngine{steeringReceiptEngine: &steeringReceiptEngine{fakeEngine: newFake(), receipts: map[string]string{}}, notes: map[string]string{}}
	s := openTest(t, engine.fakeEngine, func(config *Config) { config.Engine = engine })
	jobs := []Job{}
	for _, name := range []string{"noted", "plain", "hostile"} {
		job, err := s.Schedule(ctx, JobSpec{Name: name, Prompt: name, Kind: "heartbeat", ConversationID: "root", Interval: time.Hour, At: time.Now(), Timezone: "UTC"})
		if err != nil {
			t.Fatal(err)
		}
		if err = s.admitDue(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	if _, err := s.Steer(WithRunDestination(ctx, "root", ""), "root", func(key, text string, _ store.Source) error { engine.receipts[key] = "failed"; return nil }); err != nil {
		t.Fatal(err)
	}
	occurrence := func(jobID string) Occurrence {
		occurrences, err := s.Occurrences(ctx, jobID)
		if err != nil || len(occurrences) != 1 {
			t.Fatalf("occurrences %+v %v", occurrences, err)
		}
		return occurrences[0]
	}
	engine.notes["task:"+occurrence(jobs[0].ID).ID] = store.FailureCheckpointSave
	engine.notes["task:"+occurrence(jobs[2].ID).ID] = "tool/execute UPSTREAM-SECRET-7f3a"
	if err := s.reconcileSteering(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := occurrence(jobs[0].ID); got.Status != "failed" || got.Error != "steered input run failed (tool/checkpoint-save); effects may have occurred" {
		t.Fatalf("noted failure %+v", got)
	}
	for _, job := range jobs[1:] {
		if got := occurrence(job.ID); got.Status != "failed" || got.Error != "steered input run failed; effects may have occurred" {
			t.Fatalf("%s failure %+v", job.Name, got)
		}
	}
	if engine.count() != 0 {
		t.Fatal("failed steered work replayed")
	}
}
