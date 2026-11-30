package tasks

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// This fake commits answers into a separate real SQLite database, reproducing
// the engine/tasks commit boundary without sharing a transaction.
type receiptEngine struct {
	*fakeEngine
	db                     *sql.DB
	mu                     sync.Mutex
	keys                   []string
	lostAck, lookupFailure bool
}

func newReceiptEngine(t *testing.T) *receiptEngine {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "engine.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE receipts(input_key TEXT PRIMARY KEY,answer TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &receiptEngine{fakeEngine: newFake(), db: db}
}
func (e *receiptEngine) RespondInput(ctx context.Context, conv, key, text string) (string, error) {
	e.mu.Lock()
	e.keys = append(e.keys, key)
	lost := e.lostAck
	e.mu.Unlock()
	answer, err := e.fakeEngine.Respond(ctx, conv, text)
	if err != nil {
		return "", err
	}
	if _, err = e.db.ExecContext(ctx, `INSERT INTO receipts(input_key,answer) VALUES(?,?)`, key, answer); err != nil {
		return "", err
	}
	if lost {
		return "", errors.New("committed engine answer acknowledgement lost")
	}
	return answer, nil
}
func (e *receiptEngine) CompletedResponse(ctx context.Context, key string) (string, bool, error) {
	e.mu.Lock()
	fail := e.lookupFailure
	e.mu.Unlock()
	if fail {
		return "", false, errors.New("engine receipt unavailable")
	}
	var answer string
	err := e.db.QueryRowContext(ctx, `SELECT answer FROM receipts WHERE input_key=?`, key).Scan(&answer)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return answer, err == nil, err
}
func openReceiptTasks(t *testing.T, e *receiptEngine, deliver func(context.Context, Delivery) error) *Service {
	t.Helper()
	s, err := Open(Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, Workers: 1, PollInterval: 2 * time.Millisecond, Deliver: deliver})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func commitBeforeCrash(t *testing.T, s *Service, e *receiptEngine) work {
	t.Helper()
	ctx := context.Background()
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.RespondInput(ctx, w.conv, "task:"+w.id, w.prompt); err != nil {
		t.Fatal(err)
	}
	// No s.finish: model final is durable, the tasks receipt is still running.
	return w
}

func TestRecoverCommittedJobAnswerAcrossDatabaseCrashGap(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	e.stopAll()
	received := make(chan Delivery, 2)
	s := openReceiptTasks(t, e, func(_ context.Context, d Delivery) error { received <- d; return nil })
	j, err := s.Schedule(ctx, JobSpec{Name: "gap", Prompt: "steplimit", At: time.Now(), Timezone: "UTC", Destination: "root-route"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	w := commitBeforeCrash(t, s, e)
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
	case d := <-received:
		if d.ID != w.id || d.Text != testStopNote || d.Destination != "root-route" || d.Error != "" {
			t.Fatalf("lost recovered delivery %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("committed answer not delivered")
	}
	eventually(t, func() bool {
		o, e := recovered.Occurrences(ctx, j.ID)
		return e == nil && len(o) == 1 && o[0].Status == "completed" && o[0].DeliveryStatus == "delivered"
	})
	if e.count() != 1 {
		t.Fatal("recovery reexecuted model")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.keys) != 1 || e.keys[0] != "task:"+w.id {
		t.Fatalf("unstable correlation keys %+v", e.keys)
	}
}

func TestRecoverCommittedChildCreatesOneDurableParentNotice(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	s := openReceiptTasks(t, e, nil)
	child, err := s.Spawn(ctx, "root-route", "child", "child result")
	if err != nil {
		t.Fatal(err)
	}
	w := commitBeforeCrash(t, s, e)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	// Recovery and notification admit are inspectable without running any model.
	if err = recovered.recoverExecutions(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = recovered.notifyParents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	children, err := recovered.Collect(ctx, "root-route")
	if err != nil || len(children) != 1 || children[0].Status != "completed" || children[0].Result != "answer:child result" {
		t.Fatalf("lost child final %+v %v", children, err)
	}
	var count int
	var prompt, destination string
	if err = recovered.db.QueryRow(`SELECT COUNT(*),prompt,destination FROM work WHERE sender_id=? AND conversation_id='root-route' AND dedup_key=?`, child.ID, "completion:"+w.id).Scan(&count, &prompt, &destination); err != nil || count != 1 || !strings.Contains(prompt, "answer:child result") || destination != "root-route" {
		t.Fatalf("notice missing count=%d prompt=%q dest=%q err=%v", count, prompt, destination, err)
	}
	if e.count() != 1 {
		t.Fatal("recovering child reran model")
	}
}

func TestUnknownReceiptStaysInterruptedAndLookupFailureBlocksStartup(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	s := openReceiptTasks(t, e, nil)
	child, err := s.Spawn(ctx, "root", "unknown", "unknown effects")
	if err != nil {
		t.Fatal(err)
	}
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
	e.mu.Lock()
	e.lookupFailure = true
	e.mu.Unlock()
	if err = recovered.Start(ctx); err == nil {
		t.Fatal("lookup failure silently treated as unknown execution")
	}
	var status string
	if err = recovered.db.QueryRow(`SELECT status FROM agents WHERE id=?`, child.ID).Scan(&status); err != nil || status != "running" {
		t.Fatalf("failed recovery mutated status %q %v", status, err)
	}
	e.mu.Lock()
	e.lookupFailure = false
	e.mu.Unlock()
	start(t, recovered)
	children, err := recovered.Collect(ctx, "root")
	if err != nil || children[0].Status != "interrupted" {
		t.Fatalf("unknown execution not interrupted %+v %v", children, err)
	}
	if err = recovered.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	e.fakeEngine.mu.Lock()
	defer e.fakeEngine.mu.Unlock()
	for _, c := range e.calls {
		if c.conv == child.ID {
			t.Fatal("unknown model execution replayed")
		}
	}
}

func TestCancelledOccurrenceNeverDeliversCommittedEngineAnswer(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	s := openReceiptTasks(t, e, func(context.Context, Delivery) error { t.Error("cancelled result delivered"); return nil })
	j, err := s.Schedule(ctx, JobSpec{Name: "cancel", Prompt: "committed", At: time.Now(), Timezone: "UTC", Destination: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	w := commitBeforeCrash(t, s, e)
	if err = s.CancelOccurrence(ctx, w.id); err != nil {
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
	o, err := recovered.Occurrences(ctx, j.ID)
	if err != nil || len(o) != 1 || o[0].Status != "cancelled" || o[0].DeliveryStatus != "" {
		t.Fatalf("cancelled receipt revived %+v %v", o, err)
	}
	if e.count() != 1 {
		t.Fatal("cancelled receipt reran")
	}
}

func TestLiveLostEngineAcknowledgementRecoversKnownFinal(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	e.lostAck = true
	s := openReceiptTasks(t, e, nil)
	j, err := s.Schedule(ctx, JobSpec{Name: "lost ack", Prompt: "done", At: time.Now(), Timezone: "UTC", Destination: "root"})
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
	o, err := s.Occurrences(ctx, j.ID)
	if err != nil || len(o) != 1 || o[0].Status != "completed" || o[0].Result != "answer:done" || o[0].Error != "" || o[0].DeliveryStatus != "" {
		t.Fatalf("known committed final discarded %+v %v", o, err)
	}
}

func TestLiveReceiptLookupFailureWaitsForReconciliation(t *testing.T) {
	ctx := context.Background()
	e := newReceiptEngine(t)
	e.lostAck = true
	e.lookupFailure = true
	s := openReceiptTasks(t, e, nil)
	child, err := s.Spawn(ctx, "root", "lookup later", "done")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='root'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("uncertain receipt emitted premature parent failure")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.lookupFailure = false
	e.mu.Unlock()
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if err = recovered.recoverExecutions(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := recovered.Collect(ctx, "root")
	if err != nil || got[0].ID != child.ID || got[0].Status != "completed" || got[0].Result != "answer:done" {
		t.Fatalf("late receipt lost %+v %v", got, err)
	}
	if e.count() != 1 {
		t.Fatal("lookup recovery replayed model")
	}
}
