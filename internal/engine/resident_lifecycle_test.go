package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestResidentStopRecoveryAndReadOnly(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db}
	s := e.get(id)
	s.gate <- struct{}{}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.RequireSessionAdmission(ctx, id); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err = e.FinishResidentStop(stopped, id, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-s.gate
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	calls := 0
	e = archiveEngine(t, db, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		calls++
		return provider.Result{Text: "ok"}, nil
	}))
	defer e.Close()
	e.Tasks, err = tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, ResidentEpoch: e.ResidentEpochAt, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Tasks.Close()
	if err = e.RecoverResident(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := db.Resident(ctx, id)
	if err != nil || state.Mode != store.ResidentOff {
		t.Fatal(state, err)
	}
	if _, err = e.Tasks.Enqueue(ctx, id, "off", "no wake", store.Source{Kind: "host"}); !errors.Is(err, tasks.ErrFenced) {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "must not enter"); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if _, _, err = e.TryRespondInput(ctx, id, "work", "must not enter"); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if _, err = e.ContextInspection(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RequestCompaction(ctx, id, ""); err == nil {
		t.Fatal("compaction admitted")
	}
	if _, err = db.AppendVoice(ctx, id, "call", 0, []store.VoiceFrame{{Speaker: store.VoiceOwner, Text: "test", EndMS: 100}}, 1); !errors.Is(err, store.ErrResidentNotOn) {
		t.Fatal(err)
	}
	if history, err := db.Messages(ctx, id); err != nil || len(history) != 0 || calls != 0 {
		t.Fatal(history, calls, err)
	}
	if raw, err := db.GetState(ctx, "context:projection:"+id); err != nil || len(raw) != 0 {
		t.Fatal(string(raw), err)
	}
	other, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, other, "ordinary"); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.RequireResidentEpoch(ctx, id, 1); !errors.Is(err, ErrResidentOff) {
		t.Fatal(err)
	}
	if err = e.RequireResidentEpoch(ctx, id, 2); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
	if state, err = db.Resident(ctx, id); err != nil || state.OnSinceNS == 0 {
		t.Fatal(state, err)
	}
	if _, err = e.ResidentEpochAt(ctx, id, state.OnSinceNS-1); !errors.Is(err, tasks.ErrFenced) {
		t.Fatalf("job due before re-enable: %v", err)
	}
	for _, scheduled := range []int64{0, state.OnSinceNS} {
		if epoch, err := e.ResidentEpochAt(ctx, id, scheduled); err != nil || epoch != 2 {
			t.Fatal(scheduled, epoch, err)
		}
	}
}

func TestResidentStopDetachesManualReflection(t *testing.T) {
	for _, outcome := range []string{reflectionNoop, "invalid report"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			f := newReflectionFixture(t)
			id, err := f.e.Store.CreateResident(ctx)
			if err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			entered := make(chan struct{})
			f.setReflector(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
				close(entered)
				select {
				case <-release:
					return provider.Result{Text: outcome}, nil
				case <-ctx.Done():
					return provider.Result{}, ctx.Err()
				}
			})
			if err = f.e.Store.Append(ctx, id, store.Message{Role: "user", Text: "first fact"}); err != nil {
				t.Fatal(err)
			}
			if _, err = f.call(id, "reflection.run", map[string]any{}); err != nil {
				t.Fatal(err)
			}
			reviewWait(t, func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			})
			run, active := f.run()
			if !active {
				t.Fatal("missing manual reflection")
			}
			if err = f.e.BeginResidentStop(ctx, id, 1); err != nil {
				t.Fatal(err)
			}
			if err = f.e.FinishResidentStop(ctx, id, 1); err != nil {
				t.Fatal(err)
			}
			if _, active = f.run(); active {
				t.Fatal("profile slot still occupied")
			}
			before, seen, err := f.e.reflectionCursor(ctx, id)
			if err != nil || !seen {
				t.Fatal(before, err)
			}
			close(release)
			reviewWait(t, func() bool {
				children, err := f.e.Tasks.Collect(ctx, id)
				return err == nil && len(children) == 1 && children[0].ID == run.Child && children[0].Status == "completed"
			})
			f.turn("ordinary conversation")
			after, _, err := f.e.reflectionCursor(ctx, id)
			if err != nil || before != after {
				t.Fatal(before, after, err)
			}
			if _, err = f.call(id, "reflection.run", map[string]any{}); !errors.Is(err, ErrResidentOff) {
				t.Fatal(err)
			}
		})
	}
}
