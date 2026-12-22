package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

// withContext gives the fixture a context manager whose summarizer counts calls.
func (f *fixture) withContext(t *testing.T) *atomic.Int32 {
	t.Helper()
	ctx := context.Background()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	summaries := &atomic.Int32{}
	manager, err := contextmanager.New(mem, f.e.Store, func(context.Context, string) (string, error) {
		summaries.Add(1)
		return "Earlier context summarized.", nil
	}, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.e.Context = manager
	return summaries
}

func waitCompaction(t *testing.T, e *engine.Engine, conversation string) engine.CompactionStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, err := e.CompactionStatus(context.Background(), conversation)
		if err != nil {
			t.Fatal(err)
		}
		if !status.Pending && status.Status != "idle" {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("compaction still %+v", status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManualCompactionRunsWithoutNewInput(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	summaries := f.withContext(t)
	conversation := f.create(t, "create", "idle")
	for _, text := range []string{"old one", "old two", "old three"} {
		if err := f.e.Store.Append(ctx, conversation, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.h.RequestCompaction(ctx, host.CompactRequest{RequestID: "c1", ConversationID: conversation}); err != nil {
		t.Fatal(err)
	}
	status := waitCompaction(t, f.e, conversation)
	runs, err := f.e.Store.RecentRuns(ctx, conversation, 10)
	if err != nil || status.Status != "completed" || summaries.Load() != 1 || len(runs) != 0 {
		t.Fatalf("status %+v summaries=%d runs=%d %v", status, summaries.Load(), len(runs), err)
	}
}

func TestManualCompactionDuringRunAppliesWhenRunEnds(t *testing.T) {
	ctx := context.Background()
	p := &scripted{release: make(chan struct{}), started: make(chan string, 8)}
	f := newFixture(t, p, "")
	summaries := f.withContext(t)
	conversation := f.create(t, "create", "busy")
	for _, text := range []string{"old one", "old two", "old three"} {
		if err := f.e.Store.Append(ctx, conversation, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "block: work"}); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if _, err := f.h.RequestCompaction(ctx, host.CompactRequest{RequestID: "c1", ConversationID: conversation}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if status, _ := f.e.CompactionStatus(ctx, conversation); !status.Pending || summaries.Load() != 0 {
		t.Fatalf("compaction must wait for the active run: %+v summaries=%d", status, summaries.Load())
	}
	close(p.release)
	if r := waitWork(t, f.h, "i1", "completed", "failed"); r.WorkStatus != "completed" {
		t.Fatalf("run %+v", r)
	}
	status := waitCompaction(t, f.e, conversation)
	runs, err := f.e.Store.RecentRuns(ctx, conversation, 10)
	if err != nil || status.Status != "completed" || summaries.Load() != 1 || len(runs) != 1 {
		t.Fatalf("status %+v summaries=%d runs=%d %v", status, summaries.Load(), len(runs), err)
	}
}

func TestPendingCompactionResumesOnStart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	summaries := f.withContext(t)
	conversation := f.create(t, "create", "restart")
	for _, text := range []string{"old one", "old two", "old three"} {
		if err := f.e.Store.Append(ctx, conversation, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	// A request recorded before a restart, with no host goroutine behind it.
	if _, err := f.e.RequestCompaction(ctx, conversation, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.h.ResumeCompactions(ctx); err != nil {
		t.Fatal(err)
	}
	if status := waitCompaction(t, f.e, conversation); status.Status != "completed" || summaries.Load() != 1 {
		t.Fatalf("status %+v summaries=%d", status, summaries.Load())
	}
}

// blockingContext gives the fixture a summarizer whose first call waits for release.
func (f *fixture) blockingContext(t *testing.T) (started, release chan struct{}, prompts func() []string) {
	t.Helper()
	ctx := context.Background()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	started, release = make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var seen []string
	manager, err := contextmanager.New(mem, f.e.Store, func(_ context.Context, prompt string) (string, error) {
		mu.Lock()
		seen = append(seen, prompt)
		first := len(seen) == 1
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
		return "Earlier context summarized.", nil
	}, contextmanager.Config{TailTokens: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.e.Context = manager
	return started, release, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

func appendUsers(t *testing.T, f *fixture, conversation string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if err := f.e.Store.Append(context.Background(), conversation, store.Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
}

// A distinct request admitted while a summary runs stays pending with its own
// focus and is applied after that attempt.
func TestCompactionRequestDuringAttemptIsNotOverwritten(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	started, release, prompts := f.blockingContext(t)
	conversation := f.create(t, "create", "serial")
	appendUsers(t, f, conversation, "old one", "old two", "old three")
	if _, err := f.h.RequestCompaction(ctx, host.CompactRequest{RequestID: "c1", ConversationID: conversation, Instructions: "first"}); err != nil {
		t.Fatal(err)
	}
	<-started
	if r, err := f.h.RequestCompaction(ctx, host.CompactRequest{RequestID: "c2", ConversationID: conversation, Instructions: "second"}); err != nil || r.Duplicate {
		t.Fatalf("second request %+v %v", r, err)
	}
	if status, _ := f.e.CompactionStatus(ctx, conversation); !status.Pending || status.Instructions != "second" {
		t.Fatalf("second request not recorded: %+v", status)
	}
	close(release)
	// Only an attempt applying generation 2 clears pending; the first attempt
	// finishing must not overwrite the second request with its own focus.
	status := waitCompaction(t, f.e, conversation)
	if status.Status != "completed" || status.Instructions != "second" || status.Generation != 2 || !strings.Contains(prompts()[0], "\nfirst\nREQUESTED FOCUS") {
		t.Fatalf("second request lost: status %+v", status)
	}
}

// A same-ID retry during the attempt is the same request: one summary.
func TestCompactionSameRequestDuringAttemptRunsOnce(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	started, release, prompts := f.blockingContext(t)
	conversation := f.create(t, "create", "same")
	appendUsers(t, f, conversation, "old one", "old two", "old three")
	request := host.CompactRequest{RequestID: "c1", ConversationID: conversation, Instructions: "first"}
	if _, err := f.h.RequestCompaction(ctx, request); err != nil {
		t.Fatal(err)
	}
	<-started
	if r, err := f.h.RequestCompaction(ctx, request); err != nil || !r.Duplicate {
		t.Fatalf("retry %+v %v", r, err)
	}
	close(release)
	status := waitCompaction(t, f.e, conversation)
	if len(prompts()) != 1 || status.Status != "completed" || status.Generation != 1 {
		t.Fatalf("prompts=%d status %+v", len(prompts()), status)
	}
}

// An unreadable pending record is reported and skipped; the others resume.
func TestResumeSkipsUnreadablePendingRecord(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	summaries := f.withContext(t)
	conversation := f.create(t, "create", "good")
	appendUsers(t, f, conversation, "old one", "old two", "old three")
	if err := f.e.Store.PutState(ctx, engine.CompactionPendingPrefix+"0000broken", json.RawMessage(`"not a status"`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.RequestCompaction(ctx, conversation, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.h.ResumeCompactions(ctx); err != nil {
		t.Fatal(err)
	}
	if status := waitCompaction(t, f.e, conversation); status.Status != "completed" || summaries.Load() != 1 {
		t.Fatalf("status %+v summaries=%d", status, summaries.Load())
	}
}

// Standalone compaction follows run admission: a leftover request of a
// deleted child agent is not compacted.
func TestStandaloneCompactionRequiresSessionAdmission(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	summaries := f.withContext(t)
	child, err := f.e.Store.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	appendUsers(t, f, child, "old one", "old two", "old three")
	// Same busy_timeout as the task service, which may be writing.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.home, "tasks.sqlite")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO agents(id,parent_id,name,status) VALUES(?,'parent','done','deleted')`, child); err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.RequestCompaction(ctx, child, ""); err != nil {
		t.Fatal(err)
	}
	if err = f.e.CompactPending(ctx, child); err == nil || summaries.Load() != 0 {
		t.Fatalf("compacted a deleted child: %v summaries=%d", err, summaries.Load())
	}
}

// A request that fails before the context records an attempt is still
// resolved with a finish time, so clients stop showing it as running.
func TestCompactionSetupFailureResolvesRequest(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if f.e.Context, err = contextmanager.NewWithResolver(mem, f.e.Store, func(context.Context, string) (contextmanager.Config, contextmanager.SummarizeFunc, error) {
		return contextmanager.Config{}, nil, errors.New("model unavailable")
	}); err != nil {
		t.Fatal(err)
	}
	conversation := f.create(t, "create", "setup")
	before := time.Now().UnixNano()
	if _, err = f.h.RequestCompaction(ctx, host.CompactRequest{RequestID: "c1", ConversationID: conversation}); err != nil {
		t.Fatal(err)
	}
	status := waitCompaction(t, f.e, conversation)
	if status.Status != "failed" || status.FinishedNS < before || status.LastAttempt != nil {
		t.Fatalf("status %+v", status)
	}
}
