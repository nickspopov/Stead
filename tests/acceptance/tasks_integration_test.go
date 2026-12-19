package acceptance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func taskRuntime(t *testing.T) (*engine.Engine, *store.Store, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		python, _ = exec.LookPath("python3.13")
	}
	db, err := store.Open(filepath.Join(root, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Provider: &provider.Bridge{Node: python, Script: filepath.Join(repo, "tests/acceptance/fake_provider.py"), Env: []string{"PATH=/usr/bin:/bin", "HOME=" + root}}, Config: engine.Config{Python: python, KernelScript: filepath.Join(repo, "python/stead_repl.py"), Provider: "kimi-coding", Model: "fixture", System: "Synthetic scheduled acceptance"}}
	// This synthetic provider has one model and no thinking levels. Validate its
	// actual fixture contract instead of consulting Pi's unrelated live catalog.
	runtime.ValidateModel = func(ctx context.Context, providerName, model, thinking string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if providerName != "kimi-coding" || model != "fixture" || thinking != "" {
			return fmt.Errorf("unsupported fixture model options: %s/%s thinking=%q", providerName, model, thinking)
		}
		return nil
	}
	t.Cleanup(func() { runtime.Close(); db.Close() })
	return runtime, db, root
}

func assertTaskFixtureModel(t *testing.T, ctx context.Context, runtime *engine.Engine, child tasks.Agent) {
	t.Helper()
	raw, err := runtime.Store.GetState(ctx, "model/"+child.ID)
	if err != nil {
		t.Fatal(err)
	}
	var options tasks.AgentOptions
	if err := json.Unmarshal(raw, &options); err != nil {
		t.Fatal(err)
	}
	if options.Provider != "kimi-coding" || options.Model != "fixture" || options.Thinking != "" || child.Model != "kimi-coding/fixture" || child.Thinking != "" {
		t.Fatalf("child admission lost validated fixture options: persisted=%+v child=%+v", options, child)
	}
}

func TestSchedulesPersistPauseCoalesceAndCancel(t *testing.T) {
	ctx := context.Background()
	runtime, _, root := taskRuntime(t)
	conversation, err := runtime.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := tasks.Config{Path: filepath.Join(root, "tasks.sqlite"), Engine: runtime, Workers: 1, PollInterval: 5 * time.Millisecond}
	service, err := tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	heartbeat, err := service.Schedule(ctx, tasks.JobSpec{Name: "synthetic-heartbeat", Kind: "heartbeat", ConversationID: conversation, Timezone: "UTC", At: time.Now().Add(-10 * time.Hour), Interval: time.Hour, Prompt: `{"mode":"echo"}`})
	if err != nil {
		t.Fatal(err)
	}
	cron, err := service.Schedule(ctx, tasks.JobSpec{Name: "synthetic-cron", Kind: "cron", Timezone: "Europe/Helsinki", Cron: "* * * * *", At: time.Now().Add(-17 * time.Minute), Prompt: `{"mode":"echo"}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []tasks.Job{heartbeat, cron} {
		if err = service.PauseJob(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	service, err = tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	jobs, err := service.Jobs(ctx)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("definitions not durable: %+v %v", jobs, err)
	}
	for _, job := range jobs {
		if job.Enabled {
			t.Fatal("pause lost across restart")
		}
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = service.ResumeJob(ctx, heartbeat.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		runs, e := service.Occurrences(ctx, heartbeat.ID)
		return e == nil && len(runs) == 1 && runs[0].Status == "completed"
	})
	if err = service.PauseJob(ctx, heartbeat.ID); err != nil {
		t.Fatal(err)
	}
	if err = service.ResumeJob(ctx, cron.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		runs, e := service.Occurrences(ctx, cron.ID)
		return e == nil && len(runs) == 1 && runs[0].Status == "completed"
	})
	if err = service.CancelJob(ctx, cron.ID); err != nil {
		t.Fatal(err)
	}
	if err = service.ResumeJob(ctx, cron.ID); err == nil {
		t.Fatal("cancelled schedule resumed")
	}
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err = service.Jobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if job.ID == heartbeat.ID && (job.Enabled || !job.Next.After(time.Now()) || job.ConversationID != conversation) {
			t.Fatalf("heartbeat phase/continuity wrong: %+v", job)
		}
		if job.ID == cron.ID && (!job.Cancelled || job.Timezone != "Europe/Helsinki" || job.DSTPolicy != "cron_standard" || job.OverlapPolicy != "skip") {
			t.Fatalf("cron policy not durable: %+v", job)
		}
	}
}

func TestFileWatchChangeOnlyAndDurableBaseline(t *testing.T) {
	ctx := context.Background()
	runtime, db, root := taskRuntime(t)
	target := filepath.Join(root, "watched.txt")
	if err := os.WriteFile(target, []byte("baseline"), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	delivered := []tasks.Delivery{}
	cfg := tasks.Config{Path: filepath.Join(root, "tasks.sqlite"), Engine: runtime, Workers: 1, PollInterval: 5 * time.Millisecond, Deliver: func(_ context.Context, d tasks.Delivery) error {
		mu.Lock()
		defer mu.Unlock()
		delivered = append(delivered, d)
		return nil
	}}
	service, err := tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	job, err := service.Schedule(ctx, tasks.JobSpec{Name: "synthetic-file-watch", Kind: "watch", Timezone: "UTC", Interval: 25 * time.Millisecond, Destination: "synthetic-slack-route", Watch: &tasks.WatchSpec{Kind: "file", Target: target}})
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	completed := func(n int) bool {
		runs, e := service.Occurrences(ctx, job.ID)
		if e != nil {
			return false
		}
		count := 0
		for _, run := range runs {
			if run.Status == "completed" {
				count++
			}
		}
		return count >= n
	}
	ledgerDSN := (&url.URL{Scheme: "file", Path: cfg.Path}).String() + "?_pragma=busy_timeout(5000)"
	ledger, err := sql.Open("sqlite", ledgerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	state := func() string {
		var s string
		if err := ledger.QueryRow("SELECT watch_state FROM jobs WHERE id=?", job.ID).Scan(&s); err != nil {
			return ""
		}
		return s
	}
	replaceTarget := func(body string) {
		t.Helper()
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, target); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool { return completed(3) })
	baseline := state()
	if baseline == "" {
		t.Fatal("watch baseline not persisted")
	}
	replaceTarget("changed")
	var changed string
	eventually(t, func() bool { s := state(); changed = s; return s != "" && s != baseline })
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	prior, err := service.Occurrences(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	service, err = tasks.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return completed(len(prior) + 2) })
	if got := state(); got != changed {
		t.Fatalf("restart lost watch baseline: got %q want %q", got, changed)
	}
	replaceTarget("changed again")
	eventually(t, func() bool { s := state(); return s != "" && s != changed })
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	// State changes without an observation error are not posted.
	var queued int
	if err = ledger.QueryRow("SELECT COUNT(*) FROM work WHERE job_id=? AND delivery_status<>''", job.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("watch state change queued for delivery: %d %v", queued, err)
	}
	mu.Lock()
	if len(delivered) != 0 {
		t.Fatalf("watch state change delivered: %+v", delivered)
	}
	mu.Unlock()
	// Watches hash local state only; they must not silently run the model.
	found, err := db.Search(ctx, "mode", 20)
	if err != nil || len(found) != 0 {
		t.Fatalf("watch unexpectedly dispatched engine: %+v %v", found, err)
	}
}

func TestSubagentA2ADedupAndCancellationFence(t *testing.T) {
	ctx := context.Background()
	runtime, _, root := taskRuntime(t)
	parent, err := runtime.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(root, "tasks.sqlite"), Engine: runtime, Workers: 2, PollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	first, err := service.Spawn(ctx, parent, "first", `{"mode":"echo"}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Spawn(ctx, parent, "second", `{"mode":"echo"}`)
	if err != nil {
		t.Fatal(err)
	}
	assertTaskFixtureModel(t, ctx, runtime, first)
	assertTaskFixtureModel(t, ctx, runtime, second)
	if _, err = service.Spawn(ctx, parent, "first", `{"mode":"echo"}`); err == nil {
		t.Fatal("duplicate child name admitted")
	}
	admission, err := service.Send(ctx, parent, first.ID, "same-operation", `{"mode":"echo"}`)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.Send(ctx, parent, first.ID, "same-operation", `{"mode":"echo"}`)
	if err != nil || duplicate.ID != admission.ID {
		t.Fatalf("A2A not deduplicated: %+v %v", duplicate, err)
	}
	if _, err = service.Send(ctx, parent, first.ID, "same-operation", `{"mode":"error"}`); err == nil {
		t.Fatal("A2A key reused for different payload")
	}
	if _, err = service.Send(ctx, first.ID, second.ID, "sibling", `{"mode":"echo"}`); err != nil {
		t.Fatalf("sibling A2A rejected: %v", err)
	}
	unrelated, err := runtime.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Send(ctx, first.ID, unrelated, "unrelated", `{"mode":"echo"}`); err == nil {
		t.Fatal("A2A admitted outside the nuclear family")
	}
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { a, e := service.Admission(ctx, admission.ID); return e == nil && a.Status == "completed" })
	children, err := service.Collect(ctx, parent)
	if err != nil || len(children) != 2 {
		t.Fatalf("child collection failed: %+v %v", children, err)
	}
	ready := filepath.Join(root, "child-ready")
	payload := fmt.Sprintf(`{"mode":"wait","ready":%q}`, ready)
	blocked, err := service.Send(ctx, parent, first.ID, "blocked", payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			a, e := service.Admission(ctx, blocked.ID)
			t.Logf("blocked admission at failure: %+v err=%v lastError=%v", a, e, service.LastError())
		}
	})
	eventually(t, func() bool { _, e := os.Stat(ready); return e == nil })
	if err = service.Cancel(ctx, parent, first.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { a, e := service.Admission(ctx, blocked.ID); return e == nil && a.Status == "cancelled" })
	if _, err = service.Send(ctx, parent, first.ID, "after-cancel", `{"mode":"echo"}`); err == nil {
		t.Fatal("cancelled child admitted new work")
	}
	if err = service.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	children, err = service.Collect(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, child := range children {
		if child.ID == first.ID && child.Status != "cancelled" {
			t.Fatalf("late provider completion overwrote cancellation: %+v", child)
		}
	}
}
