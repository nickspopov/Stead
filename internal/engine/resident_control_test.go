package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func controlEngine(t *testing.T) (*Engine, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	id, err := db.CreateResident(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return e, id, path
}

func controlStatus(t *testing.T, e *Engine) ResidentControlStatus {
	t.Helper()
	status, err := e.ResidentControlStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func waitControl(t *testing.T, e *Engine, done func(ResidentControlStatus) bool) ResidentControlStatus {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		status := controlStatus(t, e)
		if done(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("resident control status %+v", status)
		}
	}
}

func TestResidentControlOwnerOffOnAndStale(t *testing.T) {
	e, id, _ := controlEngine(t)
	ctx := t.Context()
	for name, req := range map[string]ResidentControlRequest{
		"other id":     {ID: "other", Epoch: 1, Mode: store.ResidentOff, Confirm: true},
		"stale epoch":  {ID: id, Epoch: 2, Mode: store.ResidentOff, Confirm: true},
		"unconfirmed":  {ID: id, Epoch: 1, Mode: store.ResidentOff},
		"on while on":  {ID: id, Epoch: 1, Mode: store.ResidentOn},
		"unknown mode": {ID: id, Epoch: 1, Mode: "paused", Confirm: true},
	} {
		if _, err := e.ResidentControl(ctx, req); !errors.Is(err, store.ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if status := controlStatus(t, e); status.Mode != store.ResidentOn || status.Epoch != 1 {
		t.Fatalf("refused requests changed %+v", status)
	}

	// A turn holds the gate: Off returns Stopping at once and drains after it.
	s := e.get(id)
	s.gate <- struct{}{}
	off := ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOff, Confirm: true}
	status, err := e.ResidentControl(ctx, off)
	if err != nil || status.Mode != store.ResidentStopping || !status.Finishing {
		t.Fatalf("off while a turn runs: %+v %v", status, err)
	}
	if status, err = e.ResidentControl(ctx, off); err != nil || status.Mode != store.ResidentStopping {
		t.Fatalf("repeated off: %+v %v", status, err)
	}
	if _, err = e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOn}); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("on while stopping: %v", err)
	}
	<-s.gate
	waitControl(t, e, func(s ResidentControlStatus) bool { return s.Mode == store.ResidentOff && !s.Finishing })

	if status, err = e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOn}); err != nil || status.Mode != store.ResidentOn || status.Epoch != 2 {
		t.Fatalf("on: %+v %v", status, err)
	}
	if _, err = e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOn}); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("stale on: %v", err)
	}
	if _, err = e.ResidentControl(ctx, off); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("off at the previous epoch: %v", err)
	}
}

func TestResidentControlFailedFinishIsReportedAndRetried(t *testing.T) {
	e, id, path := controlEngine(t)
	ctx := t.Context()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER fail_drain BEFORE INSERT ON state WHEN NEW.key LIKE 'process-generation/%' BEGIN SELECT RAISE(ABORT, 'synthetic secret /private/path'); END`); err != nil {
		t.Fatal(err)
	}
	off := ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOff, Confirm: true}
	if _, err = e.ResidentControl(ctx, off); err != nil {
		t.Fatal(err)
	}
	status := waitControl(t, e, func(s ResidentControlStatus) bool { return !s.Finishing })
	if status.Mode != store.ResidentStopping || status.Error != residentFinishFailed {
		t.Fatalf("failed drain: %+v", status)
	}
	if _, err = db.Exec(`DROP TRIGGER fail_drain`); err != nil {
		t.Fatal(err)
	}
	if status, err = e.ResidentControl(ctx, off); err != nil || status.Error != "" {
		t.Fatalf("retry: %+v %v", status, err)
	}
	waitControl(t, e, func(s ResidentControlStatus) bool {
		return s.Mode == store.ResidentOff && !s.Finishing && s.Error == ""
	})
}

// Close joins a waiting drain and admits no new one; the durable Stopping
// is finished by restart recovery.
func TestResidentControlCloseLeavesStoppingForRecovery(t *testing.T) {
	e, id, _ := controlEngine(t)
	ctx := t.Context()
	s := e.get(id)
	s.gate <- struct{}{}
	off := ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOff, Confirm: true}
	if _, err := e.ResidentControl(ctx, off); err != nil {
		t.Fatal(err)
	}
	e.closeResidentControl()
	if status := controlStatus(t, e); status.Finishing || status.Mode != store.ResidentStopping {
		t.Fatalf("after close %+v", status)
	}
	if status, err := e.ResidentControl(ctx, off); err != nil || status.Finishing {
		t.Fatalf("drain admitted after close: %+v %v", status, err)
	}
	<-s.gate
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if status := controlStatus(t, e); status.Mode != store.ResidentStopping {
		t.Fatalf("closed engine drained: %+v", status)
	}
	reopened := &Engine{Store: e.Store}
	defer reopened.Close()
	if err := reopened.RecoverResident(ctx); err != nil {
		t.Fatal(err)
	}
	if status := controlStatus(t, reopened); status.Mode != store.ResidentOff {
		t.Fatalf("recovered %+v", status)
	}
}

func cellStdout(t *testing.T, e *Engine, id, call string, v any) {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if m.Role != "tool" || m.ToolCallID != call {
			continue
		}
		var result struct {
			Stdout string `json:"stdout"`
		}
		if err = json.Unmarshal([]byte(m.Text), &result); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal([]byte(result.Stdout), v); err != nil {
			t.Fatalf("cell %s: %s: %v", call, m.Text, err)
		}
		return
	}
	t.Fatalf("no result for cell %s", call)
}

// The Resident turns itself Off from a cell: the call returns Stopping, the
// turn makes no further request and sends nothing, and the drain reaches Off.
func TestResidentTurnOffFromOwnCell(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	transport := &fakeTransport{}
	transport.wire(e)
	log := &eventLog{}
	e.Observer = log
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results = []provider.Result{{ToolCalls: []provider.ToolCall{reviewCell("off", actionCellPrelude+`out = {
 "off": t(stead.resident.turn_off),
 "again": t(stead.resident.turn_off),
 "reply": t(stead.resident.reply, "after off"),
}
print(json.dumps(out))`)}}}
	if _, err = e.RespondInput(ctx, id, "slack:A:1", "please turn yourself off"); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("self-off run: %v", err)
	}
	var out struct {
		Off   ResidentControlStatus  `json:"off"`
		Again struct{ Error string } `json:"again"`
		Reply struct{ Error string } `json:"reply"`
	}
	cellStdout(t, e, id, "off", &out)
	if out.Off.Mode != store.ResidentStopping || out.Off.Epoch != 1 || out.Again.Error == "" || out.Reply.Error == "" {
		t.Fatalf("cell %+v", out)
	}
	awaitLifecycles(t, log, ResidentLifecycle{Mode: store.ResidentStopping, Epoch: 1}, ResidentLifecycle{Mode: store.ResidentOff, Epoch: 1})
	if len(requests) != 1 || len(transport.sent) != 0 || len(transport.slack) != 0 || runStatus(t, e, id) != "cancelled" {
		t.Fatalf("requests %d sent %v slack %v run %s", len(requests), transport.sent, transport.slack, runStatus(t, e, id))
	}
	if _, post, _, err := e.ResidentFinalPost(ctx, "slack:A:1"); err != nil || post {
		t.Fatalf("final would post: %v %v", post, err)
	}
	if _, err = e.Respond(ctx, id, "are you there"); !errors.Is(err, ErrResidentOff) || len(requests) != 1 {
		t.Fatalf("input while Off: %v, %d requests", err, len(requests))
	}
}

// An owner Stop that cancels the self-Off turn mid-cell still ends Off.
func TestResidentTurnOffSurvivesCancelledTurn(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results = []provider.Result{{ToolCalls: []provider.ToolCall{reviewCell("off", "import time\nstead.resident.turn_off()\ntime.sleep(30)")}}}
	done := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, id, "turn off and wait"); done <- err }()
	waitControl(t, e, func(s ResidentControlStatus) bool { return s.Mode == store.ResidentStopping })
	if _, _, err = e.StopConversation(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("cancelled turn completed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("turn not cancelled")
	}
	status := waitControl(t, e, func(s ResidentControlStatus) bool { return s.Mode == store.ResidentOff && !s.Finishing })
	if status.Error != "" || len(requests) != 1 || !strings.Contains(runStatus(t, e, id), "cancel") {
		t.Fatalf("status %+v requests %d run %s", status, len(requests), runStatus(t, e, id))
	}
}

func lifecycles(events []Event) []ResidentLifecycle {
	var out []ResidentLifecycle
	for _, e := range events {
		if e.Kind == EventResidentChanged {
			out = append(out, *e.Lifecycle)
		}
	}
	return out
}

func awaitLifecycles(t *testing.T, log *eventLog, want ...ResidentLifecycle) {
	t.Helper()
	var got []ResidentLifecycle
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		log.mu.Lock()
		got = lifecycles(log.events)
		log.mu.Unlock()
		if len(got) >= len(want) {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("resident.changed %+v, want %+v", got, want)
	}
	log.take()
}

// Every committed transition and the end of a drain publish resident.changed
// with the state read after it; refused requests publish nothing.
func TestResidentControlPublishesChanges(t *testing.T) {
	e, id, _ := controlEngine(t)
	log := &eventLog{}
	e.Observer = log
	ctx := t.Context()
	if _, err := e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: 2, Mode: store.ResidentOff, Confirm: true}); !errors.Is(err, store.ErrInvalidState) {
		t.Fatal(err)
	}
	s := e.get(id)
	s.gate <- struct{}{}
	off := ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOff, Confirm: true}
	if _, err := e.ResidentControl(ctx, off); err != nil {
		t.Fatal(err)
	}
	awaitLifecycles(t, log, ResidentLifecycle{Mode: store.ResidentStopping, Epoch: 1})
	<-s.gate
	awaitLifecycles(t, log, ResidentLifecycle{Mode: store.ResidentOff, Epoch: 1})
	if _, err := e.ResidentControl(ctx, ResidentControlRequest{ID: id, Epoch: 1, Mode: store.ResidentOn}); err != nil {
		t.Fatal(err)
	}
	awaitLifecycles(t, log, ResidentLifecycle{Mode: store.ResidentOn, Epoch: 2})
	for _, event := range log.take() {
		t.Fatalf("unexpected event %+v", event)
	}
}
