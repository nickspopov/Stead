package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func startTestPushLoop(t *testing.T, m *Memory, cfg pushLoopConfig, fn func(context.Context, string) error) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.runPushLoop(ctx, fn, cfg)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("push loop did not exit on cleanup")
		}
	})
	return cancel, done
}

func TestPushLoopStartupCatchupAndNoRedundantSync(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "notes/before.md", "# Before\n\nSynthetic note.\n", "Synthetic before startup"); err != nil {
		t.Fatal(err)
	}
	want, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var pushed []string
	cfg := pushLoopConfig{
		initialRetry: 10 * time.Millisecond,
		maxRetry:     40 * time.Millisecond,
		rescan:       15 * time.Millisecond,
	}
	cancel, done := startTestPushLoop(t, m, cfg, func(_ context.Context, rev string) error {
		mu.Lock()
		pushed = append(pushed, rev)
		mu.Unlock()
		return nil
	})

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) >= 1
	}, "initial startup sync")

	// Let several rescan ticks and an extra signal pass with no new commit.
	m.signalPush()
	time.Sleep(60 * time.Millisecond)
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(pushed) != 1 || pushed[0] != want {
		t.Fatalf("got pushed=%v, want [%s]", pushed, want)
	}
}

func TestPushLoopCommitsDuringBlockedCallbackCoalesce(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	initial, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var pushed []string
	secondStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	var callCount int

	cfg := pushLoopConfig{
		initialRetry: 10 * time.Millisecond,
		maxRetry:     40 * time.Millisecond,
		rescan:       time.Hour,
	}
	cancel, done := startTestPushLoop(t, m, cfg, func(ctx context.Context, rev string) error {
		mu.Lock()
		callCount++
		n := callCount
		pushed = append(pushed, rev)
		mu.Unlock()
		if n == 2 {
			close(secondStarted)
			select {
			case <-releaseSecond:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 1 && pushed[0] == initial
	}, "initial sync")

	if err := m.Write(ctx, "notes/c1.md", "# C1\n\nSynthetic.\n", "Synthetic c1"); err != nil {
		t.Fatal(err)
	}
	rev2, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second sync to block")
	}

	// Perform multiple actual synthetic commits while callback is blocked.
	// Succeeding proves the callback holds no worktree lock and never blocks commits.
	for i := 2; i <= 5; i++ {
		name := fmt.Sprintf("notes/c%d.md", i)
		body := fmt.Sprintf("# C%d\n\nSynthetic burst %d.\n", i, i)
		if err := m.Write(ctx, name, body, fmt.Sprintf("Synthetic c%d", i)); err != nil {
			t.Fatalf("commit during blocked callback failed: %v", err)
		}
	}
	latest, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	close(releaseSecond)

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 3 && pushed[2] == latest
	}, "coalesced sync of latest revision")

	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(pushed) != 3 || pushed[0] != initial || pushed[1] != rev2 || pushed[2] != latest {
		t.Fatalf("got pushed=%v, want [%s %s %s]", pushed, initial, rev2, latest)
	}
}

func TestPushLoopSignalsAfterUpdateRefEvenOnWorktreeSyncError(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()
	if err := m.Write(ctx, "notes/a.md", "# A\n\nSynthetic.\n", "Synthetic a"); err != nil {
		t.Fatal(err)
	}
	before, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var pushed []string
	cfg := pushLoopConfig{
		initialRetry: 10 * time.Millisecond,
		maxRetry:     40 * time.Millisecond,
		rescan:       time.Hour,
	}
	startTestPushLoop(t, m, cfg, func(_ context.Context, rev string) error {
		mu.Lock()
		pushed = append(pushed, rev)
		mu.Unlock()
		return nil
	})

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 1 && pushed[0] == before
	}, "initial sync before chmod")

	notesDir := filepath.Join(m.root, "notes")
	if err := os.Chmod(notesDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(notesDir, 0700) })

	err = m.Write(ctx, "notes/b.md", "# B\n\nSynthetic.\n", "Synthetic b")
	if err == nil || !strings.Contains(err.Error(), "worktree sync failed") {
		t.Fatalf("expected worktree sync error after update-ref, got %v", err)
	}
	after, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("expected main revision to advance despite worktree sync error")
	}

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 2 && pushed[1] == after
	}, "push signal after update-ref with worktree sync error")
}

func TestPushLoopRetryAfterOutageNoBusyLoopUnderRapidWrites(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()

	var offline atomic.Bool
	var mu sync.Mutex
	type attempt struct {
		rev string
		at  time.Time
		err error
	}
	var attempts []attempt

	cfg := pushLoopConfig{
		initialRetry: 150 * time.Millisecond,
		maxRetry:     400 * time.Millisecond,
		rescan:       time.Hour,
	}
	startTestPushLoop(t, m, cfg, func(_ context.Context, rev string) error {
		var err error
		if offline.Load() {
			err = errors.New("simulated outage")
		}
		mu.Lock()
		attempts = append(attempts, attempt{rev: rev, at: time.Now(), err: err})
		mu.Unlock()
		return err
	})

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(attempts) == 1 && attempts[0].err == nil
	}, "initial sync")

	offline.Store(true)
	if err := m.Write(ctx, "notes/o0.md", "# O0\n\nSynthetic.\n", "Offline 0"); err != nil {
		t.Fatal(err)
	}
	// Wait for the first failed attempt so the loop is in retry backoff.
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(attempts) == 2 && attempts[1].err != nil
	}, "first failed attempt")

	// Rapidly commit and signal while offline; backoff must prevent a busy loop.
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("notes/o%d.md", i)
		body := fmt.Sprintf("# O%d\n\nSynthetic offline %d.\n", i, i)
		if err := m.Write(ctx, name, body, fmt.Sprintf("Offline %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		m.signalPush()
	}
	newest, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Wait for 2 more failed retries while still offline (total 3 failed attempts).
	waitFor(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(attempts) >= 4
	}, "backoff retries while offline")

	mu.Lock()
	failedCount := len(attempts) - 1
	firstGap := attempts[2].at.Sub(attempts[1].at)
	secondGap := attempts[3].at.Sub(attempts[2].at)
	mu.Unlock()
	if failedCount >= 10 {
		t.Fatalf("too many failed attempts (%d) during rapid offline writes; busy loop?", failedCount)
	}
	if firstGap < 120*time.Millisecond {
		t.Fatalf("first retry fired too early (%v), expected >= ~150ms backoff", firstGap)
	}
	if secondGap < 240*time.Millisecond {
		t.Fatalf("second retry fired too early (%v), expected >= ~300ms exponential backoff", secondGap)
	}

	// End outage; next retry must sync the newest revision.
	offline.Store(false)
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		last := attempts[len(attempts)-1]
		return last.err == nil && last.rev == newest
	}, "recovery sync of newest revision")

	// After recovery, backoff must reset so a new write wakes immediately.
	if err := m.Write(ctx, "notes/recovered.md", "# Recovered\n\nSynthetic.\n", "After recovery"); err != nil {
		t.Fatal(err)
	}
	afterRecovery, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		last := attempts[len(attempts)-1]
		return last.err == nil && last.rev == afterRecovery
	}, "immediate sync after recovery")
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("post-recovery sync took %v, expected immediate wake", elapsed)
	}
}

func TestPushLoopPeriodicRescanOutOfProcessWriter(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()

	var mu sync.Mutex
	var pushed []string
	cfg := pushLoopConfig{
		initialRetry: 10 * time.Millisecond,
		maxRetry:     40 * time.Millisecond,
		rescan:       20 * time.Millisecond,
	}
	startTestPushLoop(t, m, cfg, func(_ context.Context, rev string) error {
		mu.Lock()
		pushed = append(pushed, rev)
		mu.Unlock()
		return nil
	})

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 1
	}, "initial sync")

	// Separate Memory handle simulates an out-of-process writer (does not signal m.pushSignals).
	other, err := Open(m.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Write(ctx, "notes/external.md", "# External\n\nSynthetic.\n", "External commit"); err != nil {
		t.Fatal(err)
	}
	extRev, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pushed) == 2 && pushed[1] == extRev
	}, "periodic rescan sync of external commit")
}

func TestPushLoopCancellation(t *testing.T) {
	m := fresh(t)

	// 1. Pre-cancelled context returns immediately without calling sync.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	var called atomic.Bool
	m.RunPushLoop(preCtx, func(_ context.Context, _ string) error {
		called.Store(true)
		return nil
	})
	if called.Load() {
		t.Fatal("sync called on pre-cancelled context")
	}

	// 2. Cancel during blocked callback returns promptly without retrying.
	started := make(chan struct{})
	var calls atomic.Int32
	cfg := pushLoopConfig{
		initialRetry: time.Hour,
		maxRetry:     time.Hour,
		rescan:       time.Hour,
	}
	cancel, done := startTestPushLoop(t, m, cfg, func(ctx context.Context, _ string) error {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-ctx.Done()
		return ctx.Err()
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for callback start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("push loop did not exit after cancelling blocked callback")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("got %d callback calls after cancel, want 1", got)
	}

	// 3. Cancel during long backoff wait returns promptly.
	failed := make(chan struct{})
	cancel2, done2 := startTestPushLoop(t, m, cfg, func(_ context.Context, _ string) error {
		select {
		case <-failed:
		default:
			close(failed)
		}
		return errors.New("offline")
	})
	select {
	case <-failed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for failed attempt")
	}
	cancel2()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("push loop did not exit during backoff wait")
	}
}

func TestPushLoopConcurrentWritesRace(t *testing.T) {
	m := fresh(t)
	ctx := context.Background()

	var mu sync.Mutex
	var lastSynced string
	var calls atomic.Int32

	cfg := pushLoopConfig{
		initialRetry: 10 * time.Millisecond,
		maxRetry:     30 * time.Millisecond,
		rescan:       25 * time.Millisecond,
	}
	cancel, done := startTestPushLoop(t, m, cfg, func(ctx context.Context, rev string) error {
		// Interleave brief work and occasional transient errors.
		if calls.Add(1)%3 == 0 {
			return errors.New("transient")
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		mu.Lock()
		lastSynced = rev
		mu.Unlock()
		return nil
	})

	var wg sync.WaitGroup
	const writers = 4
	const perWriter = 4
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				name := fmt.Sprintf("notes/w%d_%d.md", id, i)
				body := fmt.Sprintf("# W%d-%d\n\nSynthetic concurrent write.\n", id, i)
				if err := m.Write(ctx, name, body, fmt.Sprintf("Concurrent %d-%d", id, i)); err != nil {
					t.Errorf("writer %d-%d failed: %v", id, i, err)
				}
			}
		}(w)
	}
	wg.Wait()

	finalRev, err := m.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastSynced == finalRev
	}, "final revision synced after concurrent writes")

	cancel()
	<-done
}

func TestNextRetryDelay(t *testing.T) {
	d := nextRetryDelay(0, 5*time.Second, 5*time.Minute)
	if d != 5*time.Second {
		t.Fatalf("got %v, want 5s", d)
	}
	d = nextRetryDelay(d, 5*time.Second, 5*time.Minute)
	if d != 10*time.Second {
		t.Fatalf("got %v, want 10s", d)
	}
	d = nextRetryDelay(3*time.Minute, 5*time.Second, 5*time.Minute)
	if d != 5*time.Minute {
		t.Fatalf("got %v, want 5m cap", d)
	}
	d = nextRetryDelay(time.Duration(1<<62), 5*time.Second, 5*time.Minute)
	if d != 5*time.Minute {
		t.Fatalf("got %v, want 5m cap on overflow", d)
	}
}
