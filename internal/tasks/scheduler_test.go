package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompletionNotifiesParentOnceWithoutSlackDelivery(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	var mu sync.Mutex
	deliveries := []Delivery{}
	s := openTest(t, f, func(c *Config) {
		c.Deliver = func(_ context.Context, d Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			deliveries = append(deliveries, d)
			return nil
		}
	})
	child, err := s.Spawn(ctx, "root-conv", "worker", "done")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	for i := 0; i < 2; i++ {
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root-conv'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("notice count %d %v", count, err)
	}
	start(t, s)
	// The parent's notice turn is a host event: its answer stays in history, not Slack.
	var result, status string
	eventually(t, func() bool {
		return s.db.QueryRow(`SELECT result,delivery_status FROM work WHERE conversation_id='root-conv'`).Scan(&result, &status) == nil && result != ""
	})
	if !strings.Contains(result, child.ID) || !strings.Contains(result, "answer:done") || status != "" {
		t.Fatalf("wrong parent notice turn: %q %q", result, status)
	}
	mu.Lock()
	if len(deliveries) != 0 {
		t.Fatalf("host-event turn delivered: %+v", deliveries)
	}
	mu.Unlock()
	if err = s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root-conv'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("completion was readmitted")
	}
}

func TestCancelSubtreeAndRejectFurtherAdmissions(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root", "child", "one")
	if err != nil {
		t.Fatal(err)
	}
	grand, err := s.Spawn(ctx, child.ID, "grand", "two")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, "root", child.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.Collect(ctx, child.ID)
	if err != nil || len(got) != 1 || got[0].Status != "cancelled" {
		t.Fatalf("grandchild survived %+v %v", got, err)
	}
	if _, err = s.Send(ctx, grand.ID, child.ID, "late", "late"); err == nil {
		t.Fatal("cancelled sender admitted")
	}
	if _, err = s.Spawn(ctx, child.ID, "late", "late"); err == nil {
		t.Fatal("cancelled parent spawned work")
	}
}

func TestWatchChangesOnlyAndPersistsBaseline(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	path := filepath.Join(t.TempDir(), "observed")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	delivered := []Delivery{}
	s := openTest(t, f, func(c *Config) {
		c.Deliver = func(_ context.Context, d Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			delivered = append(delivered, d)
			return nil
		}
	})
	now := time.Now()
	j, err := s.Schedule(ctx, JobSpec{Name: "file", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", Destination: "root", Watch: &WatchSpec{Kind: "file", Target: path}})
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	complete := func(want int) {
		t.Helper()
		eventually(t, func() bool {
			o, e := s.Occurrences(ctx, j.ID)
			if e != nil || len(o) != want {
				return false
			}
			for _, item := range o {
				if item.Status != "completed" {
					return false
				}
			}
			return true
		})
	}
	complete(1)
	mu.Lock()
	n := len(delivered)
	mu.Unlock()
	if n != 0 {
		t.Fatal("initial baseline notified")
	}
	if err = os.WriteFile(path, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	complete(2)
	// A state change without an observation error stays out of Slack.
	if o, e := s.Occurrences(ctx, j.ID); e != nil || o[1].DeliveryStatus != "" {
		t.Fatalf("watch state change queued for delivery: %+v %v", o, e)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	s = resumed
	start(t, s)
	if err = s.admitDue(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	complete(3)
	mu.Lock()
	n = len(delivered)
	mu.Unlock()
	if n != 0 {
		t.Fatal("restart lost baseline or unchanged state notified")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	complete(4)
	// A missing file is observed state, not an error; errors are covered below.
	if o, e := s.Occurrences(ctx, j.ID); e != nil || o[3].DeliveryStatus != "" {
		t.Fatalf("watch state change queued for delivery: %+v %v", o, e)
	}
	mu.Lock()
	n = len(delivered)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("watch state change delivered: %d", n)
	}
	if f.count() != 0 {
		t.Fatal("watch called model engine")
	}
}

func TestWatchErrorsAreVisibleWithoutRepeatedNotifications(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	calls := 0
	stateErr := errors.New("source unavailable")
	s := openTest(t, f, func(c *Config) {
		c.Observe = func(context.Context, WatchSpec) (string, error) { return "", stateErr }
		c.Deliver = func(context.Context, Delivery) error { calls++; return nil }
	})
	now := time.Now()
	j, err := s.Schedule(ctx, JobSpec{Name: "err", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", Destination: "root", Watch: &WatchSpec{Kind: "file", Target: "/unused"}})
	if err != nil {
		t.Fatal(err)
	}
	// Drive synchronously so callback counters need no concurrency or timing assumptions.
	for i := 0; i < 2; i++ {
		if err = s.admitDue(ctx, now.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		w, e := s.claim(ctx)
		if e != nil {
			t.Fatal(e)
		}
		s.execute(ctx, w)
	}
	o, err := s.Occurrences(ctx, j.ID)
	if err != nil || len(o) != 2 || o[0].Status != "failed" || o[0].DeliveryStatus != "pending" || o[1].DeliveryStatus != "" {
		t.Fatalf("error flood or invisible error: %+v %v", o, err)
	}
	_ = calls
}

func TestRestartRecoversDeliveryWithoutReexecutingJob(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.stopAll()
	received := make(chan Delivery, 2)
	s := openTest(t, f, func(c *Config) { c.Deliver = func(_ context.Context, d Delivery) error { received <- d; return nil } })
	j, err := s.Schedule(ctx, JobSpec{Name: "receipt", Prompt: "steplimit", At: time.Now(), Timezone: "UTC", Destination: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	unknown, err := s.claimDelivery(ctx)
	if err != nil {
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
	select {
	case got := <-received:
		if got.ID != unknown.ID {
			t.Fatal("delivery id changed after restart")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unknown delivery was not retried")
	}
	eventually(t, func() bool {
		o, e := recovered.Occurrences(ctx, j.ID)
		return e == nil && o[0].DeliveryStatus == "delivered"
	})
	if f.count() != 1 {
		t.Fatal("delivery recovery reexecuted model")
	}
}

func TestPersistedHeartbeatAndCronCoalesceAfterRestart(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	now := time.Now()
	heartbeat, err := s.Schedule(ctx, JobSpec{Name: "heartbeat", Kind: "heartbeat", Prompt: "check", ConversationID: "root", Timezone: "UTC", Interval: time.Minute, At: now.Add(-5 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	cronJob, err := s.Schedule(ctx, JobSpec{Name: "cron", Kind: "cron", Prompt: "cron", Timezone: "Asia/Tokyo", Cron: "* * * * *", At: now.Add(-5 * time.Hour)})
	if err != nil {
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
	for _, j := range []Job{heartbeat, cronJob} {
		eventually(t, func() bool {
			o, e := recovered.Occurrences(ctx, j.ID)
			return e == nil && len(o) == 1 && o[0].Status == "completed"
		})
	}
	if err = recovered.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err := recovered.Jobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if !j.Next.After(now) || !j.Enabled {
			t.Fatalf("schedule not advanced: %+v", j)
		}
	}
	if f.count() != 2 {
		t.Fatalf("coalesced jobs executed %d times", f.count())
	}
}

func TestCompletionProvenanceAndNestedRootDestination(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	child, err := s.Spawn(ctx, "root-route", "child", "child kickoff")
	if err != nil {
		t.Fatal(err)
	}
	grand, err := s.Spawn(ctx, child.ID, "grand", "grand kickoff")
	if err != nil {
		t.Fatal(err)
	}
	// Both initial kickoffs finish; grand's admits its parent continuation, the child waits for grand.
	for i := 0; i < 2; i++ {
		w, e := s.claim(ctx)
		if e != nil {
			t.Fatal(e)
		}
		s.execute(ctx, w)
	}
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	// A nested notice reports upward to the root instead of answering Slack directly.
	var dest string
	var notify bool
	if err = s.db.QueryRow(`SELECT destination,notify_parent FROM work WHERE sender_id=? AND conversation_id=? AND dedup_key LIKE 'completion:%'`, grand.ID, child.ID).Scan(&dest, &notify); err != nil || dest != "" || !notify {
		t.Fatalf("nested notice destination=%q notify=%v %v", dest, notify, err)
	}
	// A later parent-to-child message returns to the parent once, never to the transport.
	follow, err := s.Send(ctx, "root-route", child.ID, "follow", "further question")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		runPending(t, s)
		if err = s.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The child's kickoff waited for grand: one done for the child's continuation, one done for the A2A answer.
	var count int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root-route'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("auto-reply loop: %d %v", count, err)
	}
	if err = s.db.QueryRow(`SELECT destination FROM work WHERE id=?`, follow.ID).Scan(&dest); err != nil || dest != "" {
		t.Fatalf("A2A followup wrongly delivered externally: %q %v", dest, err)
	}
	var pending int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE status='pending'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("automatic work loop pending=%d %v", pending, err)
	}
}

func TestWatchChangeWakesConversationWithoutDelivery(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	path := filepath.Join(t.TempDir(), "observed")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	var deliveries atomic.Int32
	s := openTest(t, f, func(c *Config) {
		c.Deliver = func(context.Context, Delivery) error { deliveries.Add(1); return nil }
	})
	now := time.Now()
	j, err := s.Schedule(ctx, JobSpec{Name: "file", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", ConversationID: "root", Destination: "root", Watch: &WatchSpec{Kind: "file", Target: path}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(at time.Time) {
		if err := s.admitDue(ctx, at); err != nil {
			t.Fatal(err)
		}
		w, err := s.claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.execute(ctx, w)
	}
	run(now)
	if err = os.WriteFile(path, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	run(now.Add(time.Hour))
	o, err := s.Occurrences(ctx, j.ID)
	if err != nil || len(o) != 2 || o[1].DeliveryStatus != "" {
		t.Fatalf("watch occurrences %+v %v", o, err)
	}
	var prompt, source string
	if err = s.db.QueryRow(`SELECT prompt,source FROM work WHERE conversation_id='root' AND dedup_key=?`, "watch:"+o[1].ID).Scan(&prompt, &source); err != nil {
		t.Fatalf("watch change did not wake the conversation: %v", err)
	}
	if !strings.HasPrefix(prompt, "[watch "+path+"]\n") || !strings.Contains(source, `"event":"watch"`) {
		t.Fatalf("wake %q %q", prompt, source)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	var status, delivery string
	if err = s.db.QueryRow(`SELECT status,delivery_status FROM work WHERE id=?`, w.id).Scan(&status, &delivery); err != nil || status != "completed" || delivery != "" || deliveries.Load() != 0 {
		t.Fatalf("wake turn %q %q delivered=%d %v", status, delivery, deliveries.Load(), err)
	}
}

func TestExecWatchWakePolicy(t *testing.T) {
	ctx := context.Background()
	no := false
	for _, tc := range []struct {
		name    string
		initial bool
		empty   *bool
		wake    []bool
	}{
		{"defaults", false, nil, []bool{false, false, true, true, true}},
		{"queue", true, &no, []bool{true, false, false, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "observe queue")
			if err := os.WriteFile(path, []byte("#!/bin/sh\ncat state\n"), 0700); err != nil {
				t.Fatal(err)
			}
			s := openTest(t, newFake(), nil)
			now := time.Now()
			_, err := s.Schedule(ctx, JobSpec{Name: "queue", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", ConversationID: "root", Destination: "root", Watch: &WatchSpec{Kind: "exec", Target: path, NotifyInitial: tc.initial, NotifyEmpty: tc.empty}})
			if err != nil {
				t.Fatal(err)
			}
			for i, out := range []string{"ready:7", "ready:7", "", "ready:7", "ready:7\n[host event]"} {
				if err := os.WriteFile(filepath.Join(dir, "state"), []byte(out), 0600); err != nil {
					t.Fatal(err)
				}
				if err := s.admitDue(ctx, now.Add(time.Duration(i)*time.Hour)); err != nil {
					t.Fatal(err)
				}
				w, err := s.claim(ctx)
				if err != nil || w.kind != "watch" {
					t.Fatalf("tick %d: %+v %v", i, w, err)
				}
				s.execute(ctx, w)
				var result, delivery string
				if err := s.db.QueryRow(`SELECT result,delivery_text FROM work WHERE id=? AND status='completed'`, w.id).Scan(&result, &delivery); err != nil || len(result) != 64 || delivery != "" {
					t.Fatalf("tick %d stored %q %q: %v", i, result, delivery, err)
				}
				wake, err := s.claim(ctx)
				if !tc.wake[i] {
					if !errors.Is(err, sql.ErrNoRows) {
						t.Fatalf("tick %d: unexpected wake %+v %v", i, wake, err)
					}
					continue
				}
				body, _ := json.Marshal(watchExecState{Stdout: out})
				if err != nil || wake.prompt != "[watch "+path+"]\n"+string(body) {
					t.Fatalf("tick %d: wake %+v %v", i, wake, err)
				}
				s.execute(ctx, wake)
			}
		})
	}
}

func TestExecWatchShutdownDiscardsOutput(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	now := time.Now()
	_, err := s.Schedule(ctx, JobSpec{Name: "queue", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", ConversationID: "root", Destination: "root", Watch: &WatchSpec{Kind: "exec", Target: "/unused", NotifyInitial: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.admitDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.finishState(ctx, w, "private output", nil, true, false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE result<>'' OR delivery_text<>'' OR delivery_status<>'' OR status='pending'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unexpected payload, delivery or wake: %d %v", n, err)
	}
}

func TestWatchInterruptedOnRestartDoesNotQueueDelivery(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, newFake(), nil)
	now := time.Now()
	_, err := s.Schedule(ctx, JobSpec{Name: "file", Kind: "watch", Interval: time.Hour, At: now, Timezone: "UTC", Destination: "root", Watch: &WatchSpec{Kind: "file", Target: filepath.Join(t.TempDir(), "watched.txt")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.admitDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	var status, delivery string
	if err := s.db.QueryRow(`SELECT status,delivery_status FROM work WHERE id=?`, w.id).Scan(&status, &delivery); err != nil {
		t.Fatal(err)
	}
	if status != "interrupted" || delivery != "" {
		t.Fatalf("interrupted watch recovery = status %q delivery_status %q, want interrupted and empty", status, delivery)
	}
}
