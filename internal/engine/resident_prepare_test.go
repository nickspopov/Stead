package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// prepFixture is a Resident and an ordinary conversation on the engine's own
// context summarizer. Its provider answers foreground requests with "answer"
// and summaries through summary; seed fills the Resident's history during
// a run, after that run's context was built.
type prepFixture struct {
	e        *Engine
	id       string
	mu       sync.Mutex
	summary  func(context.Context) (provider.Result, error)
	reply    func(context.Context) (provider.Result, error)
	log      []string // "fg:<model>", "bg:<model>" or "fold:<model>" in call order
	seedNext bool
}

func newPrepFixture(t *testing.T) *prepFixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &prepFixture{}
	f.e = &Engine{Store: db, Harness: h, Memory: compactionMemory(t), Config: Config{Provider: "anthropic", Model: "model-a", System: "review"},
		Models:        []provider.Model{{Provider: "anthropic", ID: "model-a", ContextWindow: 40000}, {Provider: "anthropic", ID: "model-b", ContextWindow: 40000}},
		ValidateModel: func(context.Context, string, string, string) error { return nil },
		Provider:      reviewProvider(f.complete)}
	t.Cleanup(func() { _ = f.e.Close(); _ = db.Close() })
	if err = f.e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	if err = f.e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	settings := store.ResidentSettings{BudgetTokens: 8000, TailTokens: 400, SegmentTokens: 3000, FoldTokens: 500}
	resident, err := f.e.Sessions.CreateResident(ctx, sessions.CreateOptions{Name: "resident", CWD: t.TempDir()}, settings)
	if err != nil {
		t.Fatal(err)
	}
	f.id = resident.ID
	return f
}

func (f *prepFixture) complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	f.mu.Lock()
	kind := "fg"
	if r.Purpose == "summary" {
		kind = "fold"
		if isResidentPreparation(ctx) {
			kind = "bg"
		}
	}
	f.log = append(f.log, kind+":"+r.Model)
	seed := kind == "fg" && f.seedNext
	f.seedNext = false
	summary, reply := f.summary, f.reply
	f.mu.Unlock()
	if seed {
		f.seed(ctx)
	}
	if kind == "fg" {
		if reply != nil {
			return reply(ctx)
		}
		return provider.Result{Text: "answer"}, nil
	}
	if summary != nil {
		return summary(ctx)
	}
	return provider.Result{Text: "I talked about the seeds."}, nil
}

// seed appends closed exchanges well past the budget, so the next
// preparation has several full segments to fold.
func (f *prepFixture) seed(ctx context.Context) {
	for i := range 20 {
		for _, m := range []store.Message{{Role: "user", Text: "seed-" + string(rune('a'+i)) + " " + strings.Repeat("q", 3000), Source: store.Source{Kind: "owner"}}, {Role: "assistant", Text: "noted"}} {
			if err := f.e.Store.Append(ctx, f.id, m); err != nil {
				panic(err)
			}
		}
	}
}

func (f *prepFixture) set(summary, reply func(context.Context) (provider.Result, error)) {
	f.mu.Lock()
	f.summary, f.reply, f.seedNext = summary, reply, true
	f.mu.Unlock()
}

func (f *prepFixture) calls(kind string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, entry := range f.log {
		if strings.HasPrefix(entry, kind+":") {
			out = append(out, entry)
		}
	}
	return out
}

// drain waits for a preparation the last run handed its gate to.
func (f *prepFixture) drain() {
	s := f.e.get(f.id)
	s.gate <- struct{}{}
	<-s.gate
}

func within(t *testing.T, what string, run func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s blocked behind preparation", what)
	}
}

// A completed run prepares every closed segment with its own model, past
// the foreground's per-step cap, and writes no turn, run, projection or goal
// usage; ordinary chats never prepare.
func TestResidentPreparesFoldsAfterCompletedRun(t *testing.T) {
	ctx := context.Background()
	f := newPrepFixture(t)
	view, err := f.e.Harness.View(f.id, false)
	if err != nil {
		t.Fatal(err)
	}
	f.set(func(ctx context.Context) (provider.Result, error) {
		// A goal created after the first background call would be billed by
		// every later one if preparation counted as goal work.
		if g, _ := view.GoalGet(ctx); g == nil {
			if _, err := view.GoalCreate(ctx, "synthetic goal", 1_000_000, true); err != nil {
				t.Error(err)
			}
		}
		return provider.Result{Text: "I talked about the seeds.", Usage: &provider.Usage{Input: 100, Output: 10, TotalTokens: 110}}, nil
	}, nil)
	if _, err = f.e.Respond(ctx, f.id, "first"); err != nil {
		t.Fatal(err)
	}
	run, _, err := f.e.Store.LatestRun(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	projection, _ := accepted(t, f.e, f.id)
	before, err := f.e.Store.Messages(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	f.drain()
	background := f.calls("bg")
	if len(background) <= 4 || len(f.calls("fold")) != 0 {
		t.Fatalf("calls %v", f.log)
	}
	for _, call := range background {
		if call != "bg:model-a" {
			t.Fatalf("preparation used %s", call)
		}
	}
	after, err := f.e.Store.Messages(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	latest, _, err := f.e.Store.LatestRun(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := accepted(t, f.e, f.id); len(after) != len(before) || latest != run || string(again) != string(projection) {
		t.Fatalf("preparation wrote a turn, run or projection: %d/%d messages, run %s/%s", len(before), len(after), run, latest)
	}
	if g, err := view.GoalGet(ctx); err != nil || g == nil || g.TokensUsed != 0 {
		t.Fatalf("goal billed by preparation: %+v %v", g, err)
	}
	// Besides the opening's own record, folds cover whole segments between
	// the protected head and the held back newest segment.
	folds, err := f.e.Store.ResidentFolds(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	head, newest := inputID(t, f.e, f.id, "first"), inputID(t, f.e, f.id, "seed-t ")
	for _, fold := range folds {
		if fold.FromID <= head && fold.FromID == folds[0].FromID && fold.ThroughID == head && fold.Level == 1 {
			continue // the opening's own record, never shown
		}
		if fold.FromID <= head || fold.ThroughID >= newest || fold.Level == 1 && messagesIn(t, f.e, f.id, fold.FromID, fold.ThroughID) < 4 {
			t.Fatalf("prepared fold %+v outside the segments between the head [m%d] and [m%d]", fold, head, newest)
		}
	}

	ordinary, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.log = nil
	f.mu.Unlock()
	if _, err = f.e.Respond(ctx, ordinary, "hello"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if calls := f.calls("bg"); len(calls) != 0 {
		t.Fatalf("ordinary chat prepared: %v", calls)
	}
}

// blockingSummary blocks background summaries until their context ends.
func blockingSummary(started chan<- struct{}, cancelled chan<- error) func(context.Context) (provider.Result, error) {
	return func(ctx context.Context) (provider.Result, error) {
		if !isResidentPreparation(ctx) {
			return provider.Result{Text: "I talked about the seeds."}, nil
		}
		started <- struct{}{}
		<-ctx.Done()
		cancelled <- ctx.Err()
		return provider.Result{}, ctx.Err()
	}
}

// Owner input, a task wake, Stop, Off and shutdown preempt a preparation
// blocked in a call.
func TestResidentPreparationYieldsToForeground(t *testing.T) {
	ctx := context.Background()
	for _, preempt := range []string{"input", "try-input", "stop", "off", "close"} {
		t.Run(preempt, func(t *testing.T) {
			f := newPrepFixture(t)
			started, cancelled := make(chan struct{}, 8), make(chan error, 8)
			f.set(blockingSummary(started, cancelled), nil)
			if _, err := f.e.Respond(ctx, f.id, "first"); err != nil {
				t.Fatal(err)
			}
			<-started
			switch preempt {
			case "input":
				within(t, "owner input", func() error { _, err := f.e.Respond(ctx, f.id, "second"); return err })
			case "try-input":
				// A busy gate requeues the task; its retry runs once preparation yields.
				within(t, "task input", func() error {
					for {
						_, started, err := f.e.TryRespondInput(ctx, f.id, "", "wake")
						if err != nil || started {
							return err
						}
						time.Sleep(5 * time.Millisecond)
					}
				})
			case "stop":
				within(t, "Stop", func() error { _, _, err := f.e.StopConversation(ctx, f.id, ""); return err })
			case "off":
				if err := f.e.BeginResidentStop(ctx, f.id, 1); err != nil {
					t.Fatal(err)
				}
				within(t, "Off", func() error { return f.e.FinishResidentStop(ctx, f.id, 1) })
			case "close":
				within(t, "Close", f.e.Close)
			}
			if err := <-cancelled; !errors.Is(err, context.Canceled) {
				t.Fatalf("preparation call ended with %v", err)
			}
			if preempt == "stop" {
				f.drain()
				if len(f.calls("bg")) != 1 {
					t.Fatalf("preparation continued after Stop: %v", f.log)
				}
			}
			if preempt == "off" {
				state, err := f.e.Store.Resident(ctx, f.id)
				if err != nil || state.Mode != store.ResidentOff {
					t.Fatalf("resident %+v %v", state, err)
				}
				if _, err = f.e.Respond(ctx, f.id, "while off"); !errors.Is(err, ErrResidentOff) {
					t.Fatalf("Off admitted a run: %v", err)
				}
				if len(f.calls("bg")) != 1 {
					t.Fatalf("calls after Off: %v", f.log)
				}
			}
		})
	}
}

type observerFunc func(Event)

func (f observerFunc) Observe(event Event) { f(event) }

// A Stop that completes after the run finished but before the gate passes on
// (here from the run-finished observer) leaves nothing to prepare.
func TestResidentStopBeforeHandOffPreparesNothing(t *testing.T) {
	ctx := context.Background()
	f := newPrepFixture(t)
	f.e.Observer = observerFunc(func(event Event) {
		if event.Kind == EventRunFinished && event.ConversationID == f.id && event.Status == "completed" {
			if _, _, err := f.e.StopConversation(ctx, f.id, ""); err != nil {
				t.Error(err)
			}
		}
	})
	f.set(nil, nil)
	if _, err := f.e.Respond(ctx, f.id, "first"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if calls := f.calls("bg"); len(calls) != 0 {
		t.Fatalf("preparation after Stop: %v", calls)
	}
}

// A shell finishing during preparation preempts it: the completion is
// retried until the gate is free and wakes the Resident exactly once.
func TestResidentShellCompletionPreemptsPreparation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newPrepFixture(t)
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: f.e, PollInterval: 5 * time.Millisecond, ResidentEpoch: f.e.ResidentEpochAt})
	if err != nil {
		t.Fatal(err)
	}
	f.e.Tasks = service
	var attempts atomic.Int32
	shells, err := processes.Open(processes.Config{Root: t.TempDir(), Notify: func(ctx context.Context, event processes.Event) error {
		attempts.Add(1)
		return f.e.NotifyProcess(ctx, event)
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.e.Processes = shells
	t.Cleanup(func() { shells.Close(); service.Close() })
	if err = service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	started, cancelled := make(chan struct{}, 8), make(chan error, 8)
	f.set(blockingSummary(started, cancelled), nil)
	if _, err = f.e.Respond(ctx, f.id, "first"); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err = f.e.processCapability(ctx, f.id, "shell.start", json.RawMessage(`{"command":"true"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("preparation call ended with %v", err)
		}
	case <-ctx.Done():
		t.Fatal("shell completion did not preempt preparation")
	}
	for {
		messages, err := f.e.Store.Messages(ctx, f.id)
		if err != nil {
			t.Fatal(err)
		}
		wakes, answered := 0, false
		for _, m := range messages {
			if m.Source.Event == "bash-done" {
				wakes++
				answered = false
			} else if wakes > 0 && m.Role == "assistant" {
				answered = true
			}
		}
		if wakes > 1 {
			t.Fatalf("%d bash-done wakes", wakes)
		}
		if wakes == 1 && answered {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("no answered bash-done wake after %d notify attempts", attempts.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A caller already blocked on the gate when a run completes gets the gate
// before any preparation; a Resident stopping during the run prepares nothing.
func TestResidentPreparationNeverOvertakesAWaiter(t *testing.T) {
	ctx := context.Background()
	for _, waiter := range []string{"input", "off", "stopping"} {
		t.Run(waiter, func(t *testing.T) {
			f := newPrepFixture(t)
			s := f.e.get(f.id)
			release := make(chan struct{})
			waited := make(chan error, 1)
			f.set(nil, func(context.Context) (provider.Result, error) {
				if waiter != "input" {
					if err := f.e.BeginResidentStop(ctx, f.id, 1); err != nil {
						t.Error(err)
					}
				}
				if waiter == "stopping" {
					close(release)
					waited <- nil
					return provider.Result{Text: "answer"}, nil
				}
				go func() {
					if waiter == "off" {
						waited <- f.e.FinishResidentStop(ctx, f.id, 1)
						return
					}
					f.mu.Lock()
					f.reply = nil
					f.mu.Unlock()
					_, err := f.e.Respond(ctx, f.id, "second")
					waited <- err
				}()
				for {
					f.e.mu.Lock()
					n := s.waiting
					f.e.mu.Unlock()
					if n == 1 {
						break
					}
					time.Sleep(time.Millisecond)
				}
				close(release)
				return provider.Result{Text: "answer"}, nil
			})
			if _, err := f.e.Respond(ctx, f.id, "first"); err != nil {
				t.Fatal(err)
			}
			<-release
			if err := <-waited; err != nil {
				t.Fatal(err)
			}
			f.drain()
			f.mu.Lock()
			log := append([]string(nil), f.log...)
			f.mu.Unlock()
			foreground, overtaken := 0, false
			for _, entry := range log {
				if strings.HasPrefix(entry, "fg:") {
					foreground++
				}
				// Stopping and Off leave no room for preparation; input runs first.
				if strings.HasPrefix(entry, "bg:") && (waiter != "input" || foreground < 2) {
					overtaken = true
				}
			}
			if overtaken {
				t.Fatalf("preparation overtook the waiting %s: %v", waiter, log)
			}
		})
	}
}

// A failure ends preparation until the next completed run; a model changed
// during the run leaves folding to the next run's model.
func TestResidentPreparationStopsOnFailureAndModelChange(t *testing.T) {
	ctx := context.Background()
	f := newPrepFixture(t)
	failing := func(ctx context.Context) (provider.Result, error) {
		if isResidentPreparation(ctx) {
			return provider.Result{}, errors.New("provider failed (provider_failed): synthetic outage (503)")
		}
		return provider.Result{Text: "I talked about the seeds."}, nil
	}
	f.set(failing, nil)
	if _, err := f.e.Respond(ctx, f.id, "first"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if calls := f.calls("bg"); len(calls) != 1 {
		t.Fatalf("calls after a failure: %v", f.log)
	}
	f.set(nil, func(context.Context) (provider.Result, error) {
		if _, err := f.e.Sessions.SetSelection(ctx, f.id, sessions.Selection{Provider: "anthropic", Model: "model-b"}); err != nil {
			t.Error(err)
		}
		return provider.Result{Text: "answer"}, nil
	})
	if _, err := f.e.Respond(ctx, f.id, "second"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if calls := f.calls("bg"); len(calls) != 1 {
		t.Fatalf("preparation after a model change: %v", f.log)
	}
	f.set(nil, nil)
	if _, err := f.e.Respond(ctx, f.id, "third"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	for _, call := range f.calls("bg")[1:] {
		if call != "bg:model-b" {
			t.Fatalf("preparation used %s after the switch", call)
		}
	}
	if len(f.calls("bg")) < 2 {
		t.Fatalf("no preparation after the next completed run: %v", f.log)
	}
}
