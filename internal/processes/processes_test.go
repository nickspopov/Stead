package processes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "process-monitor" {
		if os.Getenv("LANG") == "stead-test-slow-monitor" {
			time.Sleep(350 * time.Millisecond)
		}
		if err := RunMonitor(context.Background(), os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func openTest(t *testing.T, cfg Config) *Service {
	t.Helper()
	if cfg.Root == "" {
		cfg.Root = t.TempDir()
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
func startTest(t *testing.T, s *Service, command string, opts Options) Handle {
	t.Helper()
	h, err := s.Start(context.Background(), "owner", command, opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func awaitTest(t *testing.T, s *Service, h Handle) Handle {
	t.Helper()
	h, err := s.Await(context.Background(), h.OwnerID, h.ID, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if h.Running {
		t.Fatal("execution still running", h)
	}
	return h
}

func TestNativeOutputCwdEnvironmentExit(t *testing.T) {
	t.Setenv("PROCESS_SECRET_CANARY", "must-not-leak")
	s := openTest(t, Config{})
	cwd := t.TempDir()
	h := startTest(t, s, `printf '%s\n' "$PWD" "$EXPLICIT" "${PROCESS_SECRET_CANARY-unset}"; printf 'warning\n' >&2; exit 7`, Options{Cwd: cwd, Env: map[string]string{"EXPLICIT": "value"}})
	h = awaitTest(t, s, h)
	if h.ExitCode == nil || *h.ExitCode != 7 || h.Status != "completed" {
		t.Fatalf("handle: %+v", h)
	}
	out, err := s.Output(context.Background(), "owner", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	physicalCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if out.Stdout != physicalCwd+"\nvalue\nunset\n" || out.Stderr != "warning\n" {
		t.Fatalf("output: %+v", out)
	}
	tail, err := s.Tail(context.Background(), "owner", h.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(tail, "\n") {
		t.Fatalf("tail=%q", tail)
	}
	if h.PID <= 0 {
		t.Fatal("missing diagnostic pid")
	}
}
func TestOwnerIsolationAndBoundedAwait(t *testing.T) {
	s := openTest(t, Config{})
	h := startTest(t, s, "/bin/sleep 30", Options{})
	for _, check := range []func() error{
		func() error { _, e := s.Poll(context.Background(), "other", h.ID); return e },
		func() error { _, e := s.Output(context.Background(), "other", h.ID); return e },
		func() error { _, e := s.Tail(context.Background(), "other", h.ID, 3); return e },
		func() error { _, e := s.Kill(context.Background(), "other", h.ID, 0); return e },
	} {
		if err := check(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("owner check: %v", err)
		}
	}
	list, err := s.List(context.Background(), "other")
	if err != nil || len(list) != 0 {
		t.Fatalf("list %+v %v", list, err)
	}
	begin := time.Now()
	running, err := s.Await(context.Background(), "owner", h.ID, 25*time.Millisecond)
	if err != nil || !running.Running || time.Since(begin) > time.Second {
		t.Fatalf("await %+v %v", running, err)
	}
	if _, err = s.Await(context.Background(), "owner", h.ID, MaxYield+1); err == nil {
		t.Fatal("unbounded yield accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.Await(ctx, "owner", h.ID, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if polled, err := s.Poll(context.Background(), "owner", h.ID); err != nil || !polled.Running {
		t.Fatal("cancelled await killed process", polled, err)
	}
}
func TestBoundedCaptureAndTail(t *testing.T) {
	s := openTest(t, Config{MaxMemoryBytes: 96, MaxDiskBytes: 256})
	h := awaitTest(t, s, startTest(t, s, `printf '%01000d\n' 1; printf 'stderr\n' >&2`, Options{}))
	out, err := s.Output(context.Background(), "owner", h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Truncated || len(out.Stdout)+len(out.Stderr)+len(out.Combined) > 96 {
		t.Fatalf("bounds %+v", out)
	}
	var total int64
	for _, name := range []string{"stdout", "stderr", "combined"} {
		st, err := os.Stat(filepath.Join(s.cfg.Root, h.ID, name))
		if err != nil {
			t.Fatal(err)
		}
		total += st.Size()
	}
	if total > 256 {
		t.Fatalf("disk %d", total)
	}
	tail, err := s.Tail(context.Background(), "owner", h.ID, 10)
	if err != nil || len(tail) > 96 {
		t.Fatal(tail, err)
	}
	h = awaitTest(t, s, startTest(t, s, "printf 'a\\nb\\nc\\n'", Options{}))
	tail, err = s.Tail(context.Background(), "owner", h.ID, 2)
	if err != nil || tail != "b\nc\n" {
		t.Fatalf("tail=%q %v", tail, err)
	}
}
func TestCancelProcessGroupEscalatesAndReaps(t *testing.T) {
	s := openTest(t, Config{})
	cwd := t.TempDir()
	h := startTest(t, s, `trap '' TERM; /bin/sleep 30 & printf '%s' "$!" > child; wait`, Options{Cwd: cwd})
	deadline := time.Now().Add(3 * time.Second)
	var raw []byte
	var err error
	for time.Now().Before(deadline) {
		raw, err = os.ReadFile(filepath.Join(cwd, "child"))
		if err == nil && len(raw) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	h, err = s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond)
	if err != nil || h.Running || h.Status != "cancelled" {
		t.Fatalf("kill %+v %v", h, err)
	}
	// A killed orphan can briefly be a zombie until the host's reaper collects it.
	output, _ := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(child)).Output()
	state := strings.TrimSpace(string(output))
	if state != "" && !strings.HasPrefix(state, "Z") {
		t.Fatalf("grandchild survived: %d %q", child, state)
	}
	if err = syscall.Kill(h.PID, 0); err == nil {
		t.Fatal("shell was not reaped")
	}
}
func TestConcurrentExecutions(t *testing.T) {
	s := openTest(t, Config{})
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h, e := s.Start(context.Background(), "owner", fmt.Sprintf("printf '%d'", i), Options{})
			if e == nil {
				h, e = s.Await(context.Background(), "owner", h.ID, 5*time.Second)
			}
			if e == nil {
				out, x := s.Output(context.Background(), "owner", h.ID)
				e = x
				if out.Stdout != strconv.Itoa(i) {
					e = fmt.Errorf("output %q", out.Stdout)
				}
			}
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	list, err := s.List(context.Background(), "owner")
	if err != nil || len(list) != 12 {
		t.Fatal(len(list), err)
	}
}
func TestPersistentMonitorSurvivesCloseAndRestartsNotifications(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	h := startTest(t, s, "/bin/sleep 0.3; printf survived", Options{Persistent: true})
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	events := make(chan Event, 4)
	s = openTest(t, Config{Root: root, Notify: func(_ context.Context, e Event) error { events <- e; return nil }})
	h = awaitTest(t, s, h)
	if h.Status != "completed" || h.ExitCode == nil || *h.ExitCode != 0 {
		t.Fatalf("persistent %+v", h)
	}
	out, err := s.Output(context.Background(), "owner", h.ID)
	if err != nil || out.Stdout != "survived" {
		t.Fatal(out, err)
	}
	select {
	case e := <-events:
		if e.ID != h.ID+":completed" || e.OwnerID != "owner" {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing recovered notification")
	}
}
func TestPersistentKillAfterReconnect(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	h := startTest(t, s, "/bin/sleep 30", Options{Persistent: true})
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, Config{Root: root})
	h, err = s.Kill(context.Background(), "owner", h.ID, 50*time.Millisecond)
	if err != nil || h.Running || h.Status != "cancelled" {
		t.Fatalf("persistent cancellation %+v %v", h, err)
	}
}
func TestRecoveryNeverSignalsStoredPIDOrReplays(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	id := newID()
	if err = os.Mkdir(filepath.Join(root, id), 0700); err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`INSERT INTO executions(id,owner,command,cwd,env,persistent,status,pid,created_ns,memory_limit,disk_limit) VALUES(?,?,?,?,?,0,'running',?,?,?,?)`, id, "owner", "touch must-not-run", root, "[]", os.Getpid(), time.Now().UnixNano(), defaultMemory, defaultDisk)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, Config{Root: root})
	h, err := s.Poll(context.Background(), "owner", id)
	if err != nil || h.Status != "interrupted" {
		t.Fatalf("recovery %+v %v", h, err)
	}
	if _, err = s.Kill(context.Background(), "owner", id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "must-not-run")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replayed execution")
	}
}
func TestNotificationRetryDurableReceipt(t *testing.T) {
	root := t.TempDir()
	var attempts atomic.Int32
	failed := make(chan struct{}, 1)
	s := openTest(t, Config{Root: root, Notify: func(_ context.Context, e Event) error {
		attempts.Add(1)
		select {
		case failed <- struct{}{}:
		default:
		}
		return errors.New("offline")
	}})
	h := awaitTest(t, s, startTest(t, s, "printf once", Options{}))
	select {
	case <-failed:
	case <-time.After(3 * time.Second):
		t.Fatal("notification never attempted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan Event, 4)
	s = openTest(t, Config{Root: root, Notify: func(_ context.Context, e Event) error { delivered <- e; return nil }})
	select {
	case e := <-delivered:
		if e.Handle.ID != h.ID {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("notification lost on restart")
	}
	if attempts.Load() < 1 {
		t.Fatal("no failed delivery")
	}
}
func TestCloseReapsOrdinaryAndRootHasSingleOwner(t *testing.T) {
	s := openTest(t, Config{})
	if other, err := Open(Config{Root: s.cfg.Root}); err == nil {
		other.Close()
		t.Fatal("multiple service owners")
	}
	h := startTest(t, s, "/bin/sleep 30", Options{})
	h, err := s.Await(context.Background(), "owner", h.ID, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if h.PID > 0 && syscall.Kill(h.PID, 0) == nil {
		t.Fatal("ordinary process survived Close")
	}
}

func TestCancelOwnerLeavesPersistentAndOtherOwners(t *testing.T) {
	s := openTest(t, Config{})
	ordinary := startTest(t, s, "/bin/sleep 30", Options{})
	persistent := startTest(t, s, "/bin/sleep 30", Options{Persistent: true})
	t.Cleanup(func() { _, _ = s.Kill(context.Background(), "owner", persistent.ID, 0) })
	other, err := s.Start(context.Background(), "other", "/bin/sleep 30", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CancelOwner(context.Background(), "owner"); err != nil {
		t.Fatal(err)
	}
	ordinary, err = s.Poll(context.Background(), "owner", ordinary.ID)
	if err != nil || ordinary.Running || ordinary.Status != "cancelled" {
		t.Fatal(ordinary, err)
	}
	for _, h := range []Handle{persistent, other} {
		h, err = s.Poll(context.Background(), h.OwnerID, h.ID)
		if err != nil || !h.Running {
			t.Fatal(h, err)
		}
	}
}

func TestStartFailureAndMonitorLossAreNotReplayed(t *testing.T) {
	s := openTest(t, Config{})
	cwd := t.TempDir()
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(context.Background(), "owner", "printf nope", Options{Cwd: cwd}); err == nil {
		t.Fatal("invalid cwd accepted")
	}
	id := newID()
	if err := os.Mkdir(filepath.Join(s.cfg.Root, id), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := s.db.Exec(`INSERT INTO executions(id,owner,command,cwd,env,persistent,status,pid,created_ns,memory_limit,disk_limit) VALUES(?,?,?,?,?,1,'running',?,?,?,?)`, id, "owner", "touch replayed", s.cfg.Root, "[]", os.Getpid(), time.Now().UnixNano(), defaultMemory, defaultDisk)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.recover(); err != nil {
		t.Fatal(err)
	}
	h, err := s.Poll(context.Background(), "owner", id)
	if err != nil || h.Status != "interrupted" {
		t.Fatal(h, err)
	}
	if err = RunMonitor(context.Background(), s.cfg.Root, id); err == nil {
		t.Fatal("monitor replayed interrupted job")
	}
	if _, err = os.Stat(filepath.Join(s.cfg.Root, "replayed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("command replayed")
	}
	if err = RunMonitor(context.Background(), s.cfg.Root, "../../elsewhere"); err == nil {
		t.Fatal("invalid monitor ID accepted")
	}
}

func TestCancellationRetainsLeaderThroughRedirectedDescendantGrace(t *testing.T) {
	s := openTest(t, Config{})
	cwd := t.TempDir()
	h := startTest(t, s, `/bin/bash -c 'trap "" TERM; echo $$ > child; exec /bin/sleep 30' >/dev/null 2>&1 & wait`, Options{Cwd: cwd})
	deadline := time.Now().Add(3 * time.Second)
	var raw []byte
	var err error
	for time.Now().Before(deadline) {
		raw, err = os.ReadFile(filepath.Join(cwd, "child"))
		if err == nil && len(raw) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	start := time.Now()
	h, err = s.Kill(context.Background(), "owner", h.ID, 100*time.Millisecond)
	if err != nil || h.Running || h.Status != "cancelled" {
		t.Fatal(h, err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("returned before cancellation grace despite live descendant")
	}
	output, _ := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(child)).Output()
	state := strings.TrimSpace(string(output))
	if state != "" && !strings.HasPrefix(state, "Z") {
		t.Fatalf("redirected descendant survived: %d %q", child, state)
	}
}

// This isolated fixture is an actual coordinator killed by its parent test.
func TestDaemonCrashFixture(t *testing.T) {
	root := os.Getenv("STEAD_PROCESS_CRASH_TEST_ROOT")
	if root == "" {
		t.Skip("isolated subprocess fixture")
	}
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := s.Start(context.Background(), "owner", `exec /bin/sleep 30`, Options{})
	if err != nil {
		t.Fatal(err)
	}
	persistent, err := s.Start(context.Background(), "owner", `exec /bin/sleep 30`, Options{Persistent: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]Handle{ordinary, persistent})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "admitted.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	select {}
}
func TestOrdinaryMonitorCancelsOnDaemonSIGKILLButPersistentSurvives(t *testing.T) {
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonCrashFixture$")
	cmd.Env = append(os.Environ(), "STEAD_PROCESS_CRASH_TEST_ROOT="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	var raw []byte
	var err error
	for time.Now().Before(deadline) {
		raw, err = os.ReadFile(filepath.Join(root, "admitted.json"))
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	var handles []Handle
	if err = json.Unmarshal(raw, &handles); err != nil {
		t.Fatal(err)
	}
	if len(handles) != 2 || handles[0].PID <= 0 || handles[1].PID <= 0 {
		t.Fatal(handles)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	s := openTest(t, Config{Root: root})
	t.Cleanup(func() { _, _ = s.Kill(context.Background(), "owner", handles[1].ID, 0) })
	ordinary := awaitTest(t, s, handles[0])
	if ordinary.Status != "cancelled" {
		t.Fatal(ordinary)
	}
	if syscall.Kill(ordinary.PID, 0) == nil {
		t.Fatal("ordinary shell survived daemon SIGKILL")
	}
	persistent, err := s.Poll(context.Background(), "owner", handles[1].ID)
	if err != nil || !persistent.Running || syscall.Kill(persistent.PID, 0) != nil {
		t.Fatal("persistent shell lost with daemon", persistent, err)
	}
}

func TestMonitorLaunchFailureHasTerminalReceipt(t *testing.T) {
	s := openTest(t, Config{MonitorExecutable: filepath.Join(t.TempDir(), "missing-monitor")})
	if _, err := s.Start(context.Background(), "owner", "printf must-not-execute", Options{}); err == nil {
		t.Fatal("launch failure not returned")
	}
	handles, err := s.List(context.Background(), "owner")
	if err != nil || len(handles) != 1 || handles[0].Status != "failed" {
		t.Fatal(handles, err)
	}
}

func TestOpaqueGenerationSurvivesReopenAndCompletionNotification(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Start(context.Background(), "owner", "/bin/sleep 0.2; printf completed", Options{Persistent: true, Generation: 9876543210})
	if err != nil {
		t.Fatal(err)
	}
	if h.Generation != 9876543210 {
		t.Fatal(h)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	events := make(chan Event, 4)
	s = openTest(t, Config{Root: root, Notify: func(_ context.Context, event Event) error { events <- event; return nil }})
	h = awaitTest(t, s, h)
	if h.Generation != 9876543210 {
		t.Fatal(h)
	}
	handles, err := s.List(context.Background(), "owner")
	if err != nil || len(handles) != 1 || handles[0].Generation != h.Generation {
		t.Fatal(handles, err)
	}
	select {
	case event := <-events:
		if event.Handle.Generation != 9876543210 {
			t.Fatal(event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("generation notification lost")
	}
}

func TestGenerationMigrationDefaultsExistingReceiptsToZero(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	// Build the pre-generation schema without running the new Open migration.
	db, err := sql.Open("sqlite", filepath.Join(root, "processes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`ALTER TABLE executions DROP COLUMN generation`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO executions(id,owner,command,cwd,env,persistent,status,created_ns,memory_limit,disk_limit) VALUES('legacy','owner','legacy command',?,'[]',0,'completed',?,?,?)`, root, time.Now().UnixNano(), defaultMemory, defaultDisk)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, Config{Root: root})
	h, err := s.Poll(context.Background(), "owner", "legacy")
	if err != nil || h.Generation != 0 {
		t.Fatal(h, err)
	}
	h, err = s.Start(context.Background(), "owner", "printf new", Options{Generation: 12})
	if err != nil {
		t.Fatal(err)
	}
	h = awaitTest(t, s, h)
	if h.Generation != 12 {
		t.Fatal(h)
	}
}

func TestTerminalObservationIsDurableScopedAndSuppressesNotification(t *testing.T) {
	root := t.TempDir()
	s, err := Open(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	h := startTest(t, s, "/bin/sleep 0.1; printf observed", Options{})
	if err = s.Observe(context.Background(), "owner", h.ID); err != nil {
		t.Fatal(err)
	}
	acknowledged, err := s.IsObserved(context.Background(), "owner", h.ID)
	if err != nil || acknowledged {
		t.Fatal("running receipt acknowledged", acknowledged, err)
	}
	h = awaitTest(t, s, h)
	if err = s.Observe(context.Background(), "other", h.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = s.IsObserved(context.Background(), "other", h.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = s.Observe(context.Background(), "owner", h.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan Event, 2)
	s = openTest(t, Config{Root: root, Notify: func(_ context.Context, event Event) error { delivered <- event; return nil }})
	acknowledged, err = s.IsObserved(context.Background(), "owner", h.ID)
	if err != nil || !acknowledged {
		t.Fatal(acknowledged, err)
	}
	select {
	case event := <-delivered:
		t.Fatal("observed completion delivered", event)
	case <-time.After(250 * time.Millisecond):
	}
}

func TestObservationAcknowledgesAlreadySelectedDeferredCallback(t *testing.T) {
	selected := make(chan struct{}, 1)
	s := openTest(t, Config{Notify: func(_ context.Context, event Event) error {
		select {
		case selected <- struct{}{}:
		default:
		}
		return errors.New("owner turn still active")
	}})
	h := awaitTest(t, s, startTest(t, s, "printf done", Options{}))
	select {
	case <-selected:
	case <-time.After(3 * time.Second):
		t.Fatal("no deferred notification")
	}
	if err := s.Observe(context.Background(), "owner", h.ID); err != nil {
		t.Fatal(err)
	}
	acknowledged, err := s.IsObserved(context.Background(), "owner", h.ID)
	if err != nil || !acknowledged {
		t.Fatal(acknowledged, err)
	}
}

func TestSlowMonitorAdmissionDoesNotBlockOtherOwnerReads(t *testing.T) {
	s := openTest(t, Config{})
	existing := awaitTest(t, s, startTest(t, s, "printf existing", Options{}))
	// LANG is allowlisted for the monitor. A private fixture flag in LANG avoids
	// changing production monitor admission or inheriting arbitrary host env.
	t.Setenv("LANG", "stead-test-slow-monitor")
	started := make(chan error, 1)
	go func() { _, err := s.Start(context.Background(), "other", "printf new", Options{}); started <- err }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		count := len(s.launching)
		s.mu.Unlock()
		if count > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	begin := time.Now()
	h, err := s.Poll(context.Background(), "owner", existing.ID)
	if err != nil || h.Running {
		t.Fatal(h, err)
	}
	if time.Since(begin) > 200*time.Millisecond {
		t.Fatal("another owner blocked by slow monitor admission")
	}
	if err = <-started; err != nil {
		t.Fatal(err)
	}
}

func TestShellLeaderExitDoesNotWaitForInheritedDescendantPipes(t *testing.T) {
	s := openTest(t, Config{})
	begin := time.Now()
	h := awaitTest(t, s, startTest(t, s, `/bin/sleep 30 & printf 'leader done'`, Options{}))
	if time.Since(begin) > 2*time.Second || h.ExitCode == nil || *h.ExitCode != 0 {
		t.Fatal(h)
	}
	out, err := s.Output(context.Background(), "owner", h.ID)
	if err != nil || out.Stdout != "leader done" {
		t.Fatal(out, err)
	}
}

func TestWrongMonitorExecutableReportsIntegrationDiagnostic(t *testing.T) {
	s := openTest(t, Config{MonitorExecutable: "/usr/bin/true"})
	h, err := s.Start(context.Background(), "owner", "printf must-not-execute", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if h.Status != "failed" || !strings.Contains(h.Error, "must dispatch process-monitor ROOT ID") {
		t.Fatal(h)
	}
}

func TestUnsettledUntilCompletionIsDelivered(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, Config{})
	check := func(generation int64, want bool) {
		t.Helper()
		if got, err := s.Unsettled(ctx, "owner", generation); err != nil || got != want {
			t.Fatalf("unsettled=%v %v, want %v", got, err, want)
		}
	}
	check(0, false)
	persistent := startTest(t, s, "/bin/sleep 30", Options{Persistent: true})
	check(0, false) // a running persistent process never holds the owner
	h := startTest(t, s, "/bin/sleep 0.2", Options{})
	check(0, true)
	awaitTest(t, s, h)
	check(0, true)  // finished, completion notice pending
	check(1, false) // a notice of an older generation is never delivered
	if err := s.Observe(ctx, "owner", h.ID); err != nil {
		t.Fatal(err)
	}
	check(0, false)
	if _, err := s.Kill(ctx, "owner", persistent.ID, 0); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionEventCarriesTheStartingRequest(t *testing.T) {
	events := make(chan Event, 1)
	s := openTest(t, Config{Notify: func(_ context.Context, event Event) error { events <- event; return nil }})
	startTest(t, s, "true", Options{OriginRequestID: "req-1"})
	select {
	case event := <-events:
		if event.OriginRequestID != "req-1" {
			t.Fatalf("event origin %q", event.OriginRequestID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no completion event")
	}
}
