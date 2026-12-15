package tasks

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// admitAt polls once at now and returns the status and error of each new
// occurrence of job, settling pending ones so the next poll sees no overlap.
func admitAt(t *testing.T, s *Service, job string, now time.Time) []string {
	t.Helper()
	before := map[string]bool{}
	occurrences, err := s.Occurrences(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range occurrences {
		before[o.ID] = true
	}
	if err = s.admitDue(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if occurrences, err = s.Occurrences(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, o := range occurrences {
		if !before[o.ID] {
			got = append(got, o.Status+":"+o.Error)
		}
	}
	if _, err = s.db.Exec(`UPDATE work SET status='completed' WHERE job_id=? AND status='pending'`, job); err != nil {
		t.Fatal(err)
	}
	return got
}

func nextOf(t *testing.T, s *Service, job string) time.Time {
	t.Helper()
	var next int64
	if err := s.db.QueryRow(`SELECT next_ns FROM jobs WHERE id=?`, job).Scan(&next); err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, next)
}

func expectAdmitted(t *testing.T, step string, got []string, want string) {
	t.Helper()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%s: %q, want [%q]", step, got, want)
	}
}

const (
	onTime = "pending:"
	missed = "skipped:missed occurrence skipped"
)

func TestResidentHeartbeatSkipsMissedDeadlinesAfterSleepAndReopen(t *testing.T) {
	ctx := context.Background()
	s, _, modes := openFenced(t)
	tick := s.cfg.PollInterval
	t0 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	modes.onSince = t0.Add(-time.Hour).UnixNano()
	beat, err := s.Schedule(ctx, JobSpec{Name: "beat", Prompt: "synthetic", Kind: "heartbeat", ConversationID: "res", Timezone: "UTC", Interval: 5 * time.Minute, At: t0, MissedPolicy: "skip"})
	if err != nil {
		t.Fatal(err)
	}
	expectAdmitted(t, "dispatch within one tick", admitAt(t, s, beat.ID, t0.Add(tick)), onTime)
	// Thirty seconds of sleep is inside the one-minute grace of other skip jobs.
	expectAdmitted(t, "wake 30s late", admitAt(t, s, beat.ID, t0.Add(5*time.Minute+30*time.Second)), missed)
	if next := nextOf(t, s, beat.ID); !next.Equal(t0.Add(10 * time.Minute)) {
		t.Fatalf("phase lost: %v", next)
	}
	expectAdmitted(t, "next deadline on phase", admitAt(t, s, beat.ID, t0.Add(10*time.Minute)), onTime)

	// Restart after three hours: 35 deadlines coalesce into one skipped row.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	s = reopened
	wake := t0.Add(3*time.Hour + 10*time.Minute + 7*time.Second)
	expectAdmitted(t, "reopen after three hours", admitAt(t, s, beat.ID, wake), missed)
	if next := nextOf(t, s, beat.ID); !next.Equal(t0.Add(3*time.Hour + 15*time.Minute)) {
		t.Fatalf("phase lost after reopen: %v", next)
	}
	if got := admitAt(t, s, beat.ID, wake.Add(time.Second)); len(got) != 0 {
		t.Fatalf("catch-up after skip: %q", got)
	}

	// Off: fenced, never kept. On at a cutoff after the deadline: still fenced.
	modes.set(false, 1)
	deadline := t0.Add(3*time.Hour + 15*time.Minute)
	expectAdmitted(t, "off", admitAt(t, s, beat.ID, deadline), "skipped:"+fencedError)
	modes.mu.Lock()
	modes.on, modes.epoch, modes.onSince = true, 2, deadline.Add(5*time.Minute+time.Nanosecond).UnixNano()
	modes.mu.Unlock()
	expectAdmitted(t, "due before On, polled on time", admitAt(t, s, beat.ID, deadline.Add(5*time.Minute+tick)), "skipped:"+fencedError)
	expectAdmitted(t, "first deadline after On", admitAt(t, s, beat.ID, deadline.Add(10*time.Minute)), onTime)
	var pending int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE job_id=? AND status IN ('completed','pending')`, beat.ID).Scan(&pending); err != nil || pending != 3 {
		t.Fatalf("admitted runs %d, want 3: %v", pending, err)
	}
}

func TestOnlyResidentHeartbeatUsesTickTolerance(t *testing.T) {
	ctx := context.Background()
	s, _, modes := openFenced(t)
	t0 := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	modes.onSince = t0.Add(-time.Hour).UnixNano()
	late := 30 * time.Second
	cases := []struct {
		name string
		spec JobSpec
		want string
	}{
		// Ordinary roots keep the one-minute grace of skip and coalesce run_once.
		{"other skip heartbeat", JobSpec{Kind: "heartbeat", ConversationID: "other", Interval: time.Minute, MissedPolicy: "skip"}, onTime},
		{"other run_once heartbeat", JobSpec{Kind: "heartbeat", ConversationID: "other", Interval: time.Minute}, onTime},
		{"resident skip interval", JobSpec{Kind: "interval", ConversationID: "res", Interval: time.Minute, MissedPolicy: "skip"}, onTime},
		// A promise of the Resident still runs once after sleep.
		{"resident once", JobSpec{ConversationID: "res"}, onTime},
		{"resident run_once heartbeat", JobSpec{Kind: "heartbeat", ConversationID: "res", Interval: time.Minute}, onTime},
		{"resident skip heartbeat", JobSpec{Kind: "heartbeat", ConversationID: "res", Interval: time.Minute, MissedPolicy: "skip"}, missed},
	}
	for _, c := range cases {
		spec := c.spec
		spec.Name, spec.Prompt, spec.Timezone, spec.At = c.name, "synthetic", "UTC", t0
		job, err := s.Schedule(ctx, spec)
		if err != nil {
			t.Fatal(c.name, err)
		}
		expectAdmitted(t, c.name, admitAt(t, s, job.ID, t0.Add(late)), c.want)
	}
}

// queueHeartbeat admits one occurrence of a new Resident heartbeat and
// returns its work ID.
func queueHeartbeat(t *testing.T, s *Service, conversation, name string) string {
	t.Helper()
	now := time.Now()
	job, err := s.Schedule(context.Background(), JobSpec{Name: name, Prompt: "synthetic", Kind: "heartbeat", ConversationID: conversation, Timezone: "UTC", Interval: time.Hour, At: now, MissedPolicy: "skip"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var id string
	if err = s.db.QueryRow(`SELECT id FROM work WHERE job_id=? AND status='pending'`, job.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// age moves the admission of work back by d, as a busy turn or sleep would.
func age(t *testing.T, s *Service, id string, d time.Duration) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE work SET created_ns=created_ns-? WHERE id=?`, int64(d), id); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedResidentHeartbeatIsDispatchedOnTimeOrSkipped(t *testing.T) {
	ctx := context.Background()
	s, engine, _ := openFenced(t)
	// A grace of two seconds keeps the on-time cases independent of test speed.
	s.cfg.PollInterval = time.Second
	busy, err := s.Enqueue(ctx, "res", "turn", "long turn", hostSource)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := s.claim(ctx); err != nil || w.id != busy.ID {
		t.Fatalf("busy turn not claimed: %v", err)
	}
	delayed := queueHeartbeat(t, s, "res", "delayed")
	ordinary := queueHeartbeat(t, s, "other", "ordinary")
	age(t, s, ordinary, time.Hour)
	if w, err := s.claim(ctx); err != nil || w.id != ordinary {
		t.Fatalf("ordinary heartbeat not claimed late: %v", err)
	}

	// Steering into the running turn absorbs a fresh heartbeat, never a late one.
	steered := queueHeartbeat(t, s, "res", "steered")
	runCtx := WithRunDestination(ctx, "res", "")
	absorbed := []string{}
	if ok, err := s.Steer(runCtx, "res", func(key, _ string, _ store.Source) error { absorbed = append(absorbed, key); return nil }); err != nil || !ok || len(absorbed) != 2 {
		t.Fatalf("fresh heartbeats not absorbed: %v %v %q", ok, err, absorbed)
	}
	late := queueHeartbeat(t, s, "res", "late steer")
	age(t, s, late, 3*time.Second)
	if ok, err := s.Steer(runCtx, "res", func(key, _ string, _ store.Source) error { t.Fatalf("late heartbeat absorbed: %s", key); return nil }); err != nil || ok {
		t.Fatalf("late steer: %v %v", ok, err)
	}
	if status, errText, _, _ := workRow(t, s, late); status != "skipped" || errText != heartbeatExpired {
		t.Fatalf("late steer row %s %q", status, errText)
	}

	// A heartbeat queued behind the busy turn for longer than the grace is
	// skipped at claim; absorbed work is not expired.
	queued := queueHeartbeat(t, s, "res", "queued")
	if _, err = s.db.Exec(`UPDATE work SET status='completed' WHERE id=?`, busy.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{queued, delayed, steered} {
		age(t, s, id, 3*time.Second)
	}
	if _, err = s.claim(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("late heartbeat claimed: %v", err)
	}
	for id, want := range map[string]string{queued: "skipped", delayed: "awaiting_response", steered: "awaiting_response"} {
		if status, _, delivery, notify := workRow(t, s, id); status != want || delivery != "" || notify != 0 {
			t.Fatalf("row %s: %s %q %d, want %s", id, status, delivery, notify, want)
		}
	}
	if engine.count() != 0 {
		t.Fatalf("engine calls %d", engine.count())
	}
}

func TestQueuedResidentHeartbeatNeverRunsAfterRestart(t *testing.T) {
	ctx := context.Background()
	s, engine, _ := openFenced(t)
	resident := queueHeartbeat(t, s, "res", "resident")
	ordinary := queueHeartbeat(t, s, "other", "ordinary")
	// A grace of two seconds leaves only restart recovery to skip the row.
	s.cfg.PollInterval = time.Second
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	engine.tasks = reopened
	start(t, reopened)
	eventually(t, func() bool {
		status, _, _, _ := workRow(t, reopened, ordinary)
		return status == "completed"
	})
	if err = reopened.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if status, errText, delivery, notify := workRow(t, reopened, resident); status != "skipped" || errText != heartbeatExpired || delivery != "" || notify != 0 {
		t.Fatalf("pre-restart heartbeat %s %q %q %d", status, errText, delivery, notify)
	}
	if engine.count() != 1 {
		t.Fatalf("engine calls %d, want only the ordinary heartbeat", engine.count())
	}
}
