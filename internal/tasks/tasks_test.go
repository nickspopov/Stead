package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type call struct{ conv, text string }
type fakeEngine struct {
	mu                 sync.Mutex
	seq, running, peak int
	calls              []call
	started            chan call
	stop               func(inputKey string) bool
}

func newFake() *fakeEngine { return &fakeEngine{started: make(chan call, 100)} }
func (f *fakeEngine) StartConversation(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	return fmt.Sprintf("conv-%d", f.seq), nil
}
func (f *fakeEngine) Respond(ctx context.Context, conv, text string) (string, error) {
	c := call{conv, text}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.running++
	if f.running > f.peak {
		f.peak = f.running
	}
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.running--; f.mu.Unlock() }()
	f.started <- c
	// Job and notice prompts carry a host label line; the fake answers the body.
	if strings.HasPrefix(text, "[") {
		if i := strings.Index(text, "]\n\n"); i >= 0 {
			text = text[i+3:]
		}
	}
	if text == "block" {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if text == "fail" {
		return "", errors.New("provider failed")
	}
	if text == "silent" {
		return " \n", nil
	}
	return "answer:" + text, nil
}
func (f *fakeEngine) Cancel(string) error { return nil }

const testStopNote = "[host] Run stopped at the 200 model step limit before a final answer."

// stopAll marks every run as stopped by the host at the step limit.
func (f *fakeEngine) stopAll() { f.stop = func(string) bool { return true } }
func (f *fakeEngine) HostStopNote(_ context.Context, key string) (string, error) {
	if f.stop != nil && f.stop(key) {
		return testStopNote, nil
	}
	return "", nil
}
func (f *fakeEngine) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }
func openTest(t *testing.T, f *fakeEngine, change func(*Config)) *Service {
	t.Helper()
	cfg := Config{Path: filepath.Join(t.TempDir(), "tasks.db"), Engine: f, Workers: 2, PollInterval: 2 * time.Millisecond}
	if change != nil {
		change(&cfg)
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
func eventually(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		if fn() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("condition did not settle")
		case <-tick.C:
		}
	}
}
func start(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func nextCall(t *testing.T, f *fakeEngine) call {
	t.Helper()
	select {
	case c := <-f.started:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("engine was not invoked")
		return call{}
	}
}

func TestSubagentDurableSpawnSendScopeAndCollect(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	a, err := s.Spawn(ctx, "parent", "research", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "pending" || f.count() != 0 {
		t.Fatalf("spawn executed inline: %+v", a)
	}
	if _, err = s.Spawn(ctx, "parent", "research", "duplicate"); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err = s.Send(ctx, "unrelated", a.ID, "x", "no"); err == nil {
		t.Fatal("unscoped send accepted")
	}
	message, err := s.Send(ctx, "parent", a.ID, "dedup", "followup")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Send(ctx, "parent", a.ID, "dedup", "followup")
	if err != nil || message.ID != again.ID {
		t.Fatalf("dedup: %+v %v", again, err)
	}
	if _, err = s.Send(ctx, "parent", a.ID, "dedup", "different"); err == nil {
		t.Fatal("dedup collision accepted")
	}
	start(t, s)
	eventually(t, func() bool {
		agents, e := s.Collect(ctx, "parent")
		return e == nil && len(agents) == 1 && agents[0].Status == "completed" && agents[0].Result == "answer:followup"
	})
	f.mu.Lock()
	childCalls := 0
	for _, c := range f.calls {
		if c.conv == a.ID {
			childCalls++
		}
	}
	f.mu.Unlock()
	if childCalls != 2 {
		t.Fatalf("child executions=%d", childCalls)
	}
	back, err := s.Send(ctx, a.ID, "parent", "reply", "from child")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { m, e := s.Admission(ctx, back.ID); return e == nil && m.Status == "completed" })
	if err = s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Collect(ctx, "parent")
	if err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("lost child: %+v %v", got, err)
	}
}

func TestBoundedWorkersCancelActiveAndPending(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	for i := 0; i < 5; i++ {
		if _, err := s.Spawn(ctx, "parent", fmt.Sprint(i), "block"); err != nil {
			t.Fatal(err)
		}
	}
	start(t, s)
	first := nextCall(t, f)
	_ = nextCall(t, f)
	eventually(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running == 2 })
	if _, err := s.Send(ctx, "parent", first.conv, "pending", "never"); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, "other", first.conv); err == nil {
		t.Fatal("foreign cancel accepted")
	}
	if err := s.Cancel(ctx, "parent", first.conv); err != nil {
		t.Fatal(err)
	}
	_ = nextCall(t, f)
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	agents, err := s.Collect(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.ID == first.conv && a.Status != "cancelled" {
			t.Fatalf("cancel overwritten: %+v", a)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.peak > 2 {
		t.Fatalf("worker bound exceeded: %d", f.peak)
	}
	for _, c := range f.calls {
		if c.text == "never" {
			t.Fatal("cancelled pending admission executed")
		}
	}
}

func TestRestartDoesNotReplayUnknownExecution(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	a, err := s.Spawn(ctx, "parent", "crash", "hello")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a process dying after claim, before any completion acknowledgement.
	if _, err = s.claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	start(t, recovered)
	got, err := recovered.Collect(ctx, "parent")
	if err != nil || len(got) != 1 || got[0].ID != a.ID || got[0].Status != "interrupted" {
		t.Fatalf("recovery: %+v %v", got, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.conv == a.ID {
			t.Fatal("unknown execution replayed")
		}
	}
}

func TestOneShotDeliveryFailureAndStableReceipt(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.stopAll()
	var mu sync.Mutex
	receipts := []Delivery{}
	s := openTest(t, f, func(c *Config) {
		c.Deliver = func(_ context.Context, d Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			receipts = append(receipts, d)
			if len(receipts) == 1 {
				return errors.New("transport unavailable")
			}
			return nil
		}
	})
	job, err := s.Schedule(ctx, JobSpec{Name: "remind", Prompt: "steplimit", At: time.Now().Add(-time.Second), Timezone: "Europe/Helsinki", Destination: "slack:owner"})
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	eventually(t, func() bool {
		o, e := s.Occurrences(ctx, job.ID)
		return e == nil && len(o) == 1 && o[0].DeliveryStatus == "delivered"
	})
	mu.Lock()
	defer mu.Unlock()
	if len(receipts) != 2 || receipts[0].ID != receipts[1].ID || receipts[0].Destination != "slack:owner" {
		t.Fatalf("receipts %+v", receipts)
	}
	if f.count() != 1 {
		t.Fatal("delivery retry reran model")
	}
	jobs, err := s.Jobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Enabled {
		t.Fatalf("one-shot still enabled %+v %v", jobs, err)
	}
}

func TestCoalescePauseResumeCancelAndDistinctOccurrence(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	now := time.Now()
	job, err := s.Schedule(ctx, JobSpec{Name: "pulse", Kind: "heartbeat", Prompt: "block", ConversationID: "existing", Interval: time.Minute, At: now.Add(-10 * time.Hour), Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	o, err := s.Occurrences(ctx, job.ID)
	if err != nil || len(o) != 1 {
		t.Fatalf("missed replay burst %+v %v", o, err)
	}
	start(t, s)
	_ = nextCall(t, f)
	if err = s.PauseJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	o, _ = s.Occurrences(ctx, job.ID)
	if len(o) != 1 {
		t.Fatal("paused job admitted work")
	}
	if err = s.ResumeJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	o, _ = s.Occurrences(ctx, job.ID)
	if len(o) != 2 || o[1].Status != "skipped" {
		t.Fatalf("overlap not skipped: %+v", o)
	}
	if err = s.CancelJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	o, _ = s.Occurrences(ctx, job.ID)
	if o[0].Status != "running" {
		t.Fatal("schedule cancel killed active occurrence")
	}
	if err = s.CancelOccurrence(ctx, o[0].ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running == 0 })
	if err = s.ResumeJob(ctx, job.ID); err == nil {
		t.Fatal("cancelled schedule resumed")
	}
}

func TestSkipMissedAndUpdatePausedJob(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	now := time.Now()
	spec := JobSpec{Name: "old", Prompt: "hello", At: now.Add(-2 * time.Hour), Timezone: "UTC", MissedPolicy: "skip"}
	j, err := s.Schedule(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	o, _ := s.Occurrences(ctx, j.ID)
	if len(o) != 1 || o[0].Status != "skipped" {
		t.Fatalf("missed not skipped %+v", o)
	}
	if err = s.PauseJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	spec.Name = "edited"
	spec.At = now.Add(time.Hour)
	updated, err := s.UpdateJob(ctx, j.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = updated
	jobs, _ := s.Jobs(ctx)
	if jobs[0].Enabled || jobs[0].Name != "edited" || jobs[0].ConversationID != j.ConversationID {
		t.Fatalf("edit changed pause or identity %+v", jobs[0])
	}
}

func TestCronDSTAndValidation(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	spring, err := parseCron("30 2 * * *", loc.String())
	if err != nil {
		t.Fatal(err)
	}
	next := spring.Next(time.Date(2026, 3, 8, 0, 0, 0, 0, loc))
	if next.Day() != 9 || next.Hour() != 2 {
		t.Fatalf("nonexistent time not skipped: %v", next)
	}
	fall, err := parseCron("30 1 * * *", loc.String())
	if err != nil {
		t.Fatal(err)
	}
	first := fall.Next(time.Date(2026, 11, 1, 0, 0, 0, 0, loc))
	second := fall.Next(first)
	if first.Day() != 1 || second.Day() != 1 || second.Sub(first) != time.Hour {
		t.Fatalf("ambiguous time policy: %v %v", first, second)
	}
	if _, err = parseCron("CRON_TZ=UTC 0 1 * * *", "UTC"); err == nil {
		t.Fatal("embedded zone accepted")
	}
	if _, err = normalizeSpec(JobSpec{Name: "x", Prompt: "p", Timezone: "UTC", Kind: "heartbeat", Interval: time.Minute}); err == nil {
		t.Fatal("heartbeat without conversation accepted")
	}
}

func TestExclusiveDatabaseOwnership(t *testing.T) {
	f := newFake()
	s := openTest(t, f, nil)
	for _, suffix := range []string{"", ".lock", "-wal", "-shm"} {
		info, err := os.Stat(s.cfg.Path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s permissions %o", suffix, info.Mode().Perm())
		}
	}
	other, err := Open(s.cfg)
	if err == nil {
		other.Close()
		t.Fatal("second owner acquired same database")
	}
}
