package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	_ "modernc.org/sqlite"
)

// warmProvider records foreground and maintenance requests. Neither path
// reaches a network.
type warmProvider struct {
	mu        sync.Mutex
	completes []provider.Request
	warms     []provider.Request
	warming   int  // maintenance calls in flight
	overlap   bool // a foreground call started while one was in flight
	reply     func(provider.Request) (provider.Result, error)
	warm      func(context.Context, provider.Request) (provider.Usage, error)
}

var _ provider.Prewarmer = (*warmProvider)(nil)

func (p *warmProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.mu.Lock()
	p.completes = append(p.completes, r)
	p.overlap = p.overlap || p.warming > 0
	reply := p.reply
	p.mu.Unlock()
	if reply != nil {
		return reply(r)
	}
	return provider.Result{Text: "answer", PrewarmBinding: "test-binding", Usage: &provider.Usage{Input: 20, Output: 5, TotalTokens: 6025, CacheRead: 6000}}, nil
}

func (p *warmProvider) Prewarm(ctx context.Context, r provider.Request, binding string, deadline time.Time) (provider.Usage, error) {
	if binding != "test-binding" || deadline.IsZero() {
		return provider.Usage{}, errors.New("missing cache route or expiry")
	}
	p.mu.Lock()
	p.warms = append(p.warms, r)
	p.warming++
	warm := p.warm
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.warming--
		p.mu.Unlock()
	}()
	if warm != nil {
		return warm(ctx, r)
	}
	return provider.Usage{Input: 20, TotalTokens: 6020, CacheRead: 6000}, nil
}

func (p *warmProvider) calls() (completes, warms []provider.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.completes), slices.Clone(p.warms)
}

type warmFixture struct {
	t    *testing.T
	path string
	mem  *memory.Memory
	p    *warmProvider
	e    *Engine
	id   string
	keys int
}

// newWarmFixture opens an On Resident on an eligible route (Opus 5.5 by default),
// with real Git memory and an owner grant of 8 requests at 45 idle minutes.
func newWarmFixture(t *testing.T) *warmFixture {
	t.Helper()
	f := &warmFixture{t: t, path: filepath.Join(t.TempDir(), "state.sqlite"), mem: compactionMemory(t), p: &warmProvider{}}
	f.open()
	ctx := context.Background()
	var err error
	if f.id, err = f.e.Store.CreateResident(ctx); err != nil {
		t.Fatal(err)
	}
	f.settings(func(s *store.ResidentSettings) { s.PrewarmDailyLimit, s.PrewarmMinutes = 8, 45 })
	return f
}

// open starts an engine on the fixture's store and memory, as a daemon start
// does. residentStepEngine defaults to a test route; this one is eligible.
func (f *warmFixture) open() {
	t := f.t
	t.Helper()
	e := residentStepEngine(t, f.path, &stepMemory{}, f.p, nil)
	e.Memory = f.mem
	e.Config.Provider, e.Config.Model, e.Config.Thinking, e.Config.CacheRetention = "anthropic", "claude-opus-5-5", "high", "long"
	var err error
	if e.Context, err = contextmanager.New(f.mem, e.Store, nil, contextmanager.Config{ContextTokens: 12000, ReservedOutputTokens: 200, SafetyTokens: 100, SummaryBytes: 300, Model: "anthropic/claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		p, m, _ := strings.Cut(selector, "/")
		return p, m, nil
	}
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	f.e = e
}

func (f *warmFixture) settings(change func(*store.ResidentSettings)) {
	f.t.Helper()
	ctx := context.Background()
	view, err := f.e.ResidentSettings(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	next := view.Settings
	change(&next)
	if _, err = f.e.UpdateResidentSettings(ctx, view.Revision, next, false); err != nil {
		f.t.Fatal(err)
	}
}

// turn runs one foreground input and waits until any preparation it handed
// its gate to has finished, so the Resident is idle.
func (f *warmFixture) turn(text string) error {
	f.t.Helper()
	f.keys++
	_, err := f.e.RespondInput(context.Background(), f.id, fmt.Sprintf("owner:warm:%d", f.keys), text)
	s := f.e.get(f.id)
	s.gate <- struct{}{}
	<-s.gate
	return err
}

// retained is the request a tick would replay and the start it is idle from.
func (f *warmFixture) retained() (provider.Request, time.Time, bool) {
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	if f.e.warm == nil {
		return provider.Request{}, time.Time{}, false
	}
	return f.e.warm.req, f.e.warm.at, true
}

func (f *warmFixture) idleSince() time.Time {
	f.t.Helper()
	_, at, ok := f.retained()
	if !ok {
		f.t.Fatal("a completed foreground run retained no request")
	}
	return at
}

func (f *warmFixture) tick(now time.Time) error {
	return f.e.prewarmResident(context.Background(), now)
}

func (f *warmFixture) warms() int {
	_, warms := f.p.calls()
	return len(warms)
}

// dump renders every stored row except the prewarm usage record, the one
// write a maintenance request may make.
func (f *warmFixture) dump() string {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	names, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		f.t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var name string
		if err = names.Scan(&name); err != nil {
			f.t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err = names.Err(); err != nil {
		f.t.Fatal(err)
	}
	names.Close()
	var out []string
	for _, table := range tables {
		rows, err := db.Query(fmt.Sprintf("SELECT * FROM %q", table))
		if err != nil {
			f.t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			f.t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err = rows.Scan(pointers...); err != nil {
				f.t.Fatal(err)
			}
			row := fmt.Sprintf("%s %q", table, values)
			if table == "state" && columns[0] == "key" && values[0] == prewarmUsageKey(f.id) {
				continue
			}
			out = append(out, row)
		}
		if err = rows.Err(); err != nil {
			f.t.Fatal(err)
		}
		rows.Close()
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// The request replayed is the final accepted foreground request, unchanged;
// replaying it writes nothing but its usage, and a tick that finds nothing
// due, or a concurrent tick, sends nothing.
func TestPrewarmReplaysFinalAcceptedRequestOnly(t *testing.T) {
	f := newWarmFixture(t)
	f.p.reply = func(r provider.Request) (provider.Result, error) {
		if completes, _ := f.p.calls(); len(completes) == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("look", `print("looked")`)}, Usage: &provider.Usage{Input: 20, Output: 5, CacheWrite: 6000}}, nil
		}
		return provider.Result{Text: "answer", PrewarmBinding: "test-binding", Usage: &provider.Usage{Input: 20, Output: 5, CacheRead: 6000}}, nil
	}
	if err := f.turn("first"); err != nil {
		t.Fatal(err)
	}
	completes, _ := f.p.calls()
	if len(completes) != 2 {
		t.Fatalf("foreground calls %d, want a tool step and a final step", len(completes))
	}
	req, at, ok := f.retained()
	if !ok || !reflect.DeepEqual(req, completes[1]) {
		t.Fatalf("retained %v, want the final accepted request exactly", ok)
	}
	if err := f.e.PrewarmResident(context.Background()); err != nil || f.warms() != 0 {
		t.Fatalf("wall-clock tick right after a run: %v, %d calls", err, f.warms())
	}
	if err := f.tick(at.Add(44 * time.Minute)); err != nil || f.warms() != 0 {
		t.Fatalf("tick before the idle interval: %v, %d calls", err, f.warms())
	}

	before := f.dump()
	now := at.Add(46 * time.Minute)
	if err := f.tick(now); err != nil {
		t.Fatal(err)
	}
	if err := f.tick(now); err != nil {
		t.Fatal(err)
	}
	if err := f.tick(now.Add(30 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	completes, warms := f.p.calls()
	if len(warms) != 1 || !reflect.DeepEqual(warms[0], completes[1]) || reflect.DeepEqual(warms[0], completes[0]) {
		t.Fatalf("maintenance calls %d, want one exact replay of the final request", len(warms))
	}
	if len(completes) != 2 {
		t.Fatalf("maintenance made %d foreground calls", len(completes)-2)
	}
	if after := f.dump(); after != before {
		t.Fatalf("maintenance changed stored state:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Two ticks due at once: one holds the gate, the other sends nothing.
	entered, release := make(chan struct{}), make(chan struct{})
	f.p.warm = func(context.Context, provider.Request) (provider.Usage, error) {
		close(entered)
		<-release
		return provider.Usage{Input: 20, TotalTokens: 6020, CacheRead: 6000}, nil
	}
	_, next, _ := f.retained()
	done := make(chan error, 1)
	go func() { done <- f.tick(next.Add(46 * time.Minute)) }()
	<-entered
	if err := f.tick(next.Add(46 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.warms() != 2 {
		t.Fatalf("concurrent ticks made %d calls, want 2 in total", f.warms())
	}
}

// After a change to settings or model selection the next real prefix differs, so no maintenance request is paid for.
func TestPrewarmSkipsChangedPrefix(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(*warmFixture) error
	}{
		{"settings", func(f *warmFixture) error {
			f.settings(func(s *store.ResidentSettings) { s.Prompt = "A changed standing prompt." })
			return nil
		}},
		{"paused", func(f *warmFixture) error {
			f.settings(func(s *store.ResidentSettings) { s.PrewarmMinutes = 0 })
			return nil
		}},
		{"conversation-thinking", func(f *warmFixture) error {
			return f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-5", "max")
		}},
		{"conversation-model-55-to-56", func(f *warmFixture) error {
			return f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-6", "high")
		}},
		{"default-thinking", func(f *warmFixture) error {
			return f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-5", "max")
		}},
		{"default-model-55-to-56", func(f *warmFixture) error {
			return f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-6", "high")
		}},
		{"retention", func(f *warmFixture) error {
			f.e.Config.CacheRetention = "short"
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newWarmFixture(t)
			if err := f.turn("first"); err != nil {
				t.Fatal(err)
			}
			at := f.idleSince()
			if err := c.change(f); err != nil {
				t.Fatal(err)
			}
			_ = f.tick(at.Add(46 * time.Minute))
			_ = f.tick(at.Add(50 * time.Minute))
			completes, warms := f.p.calls()
			if len(warms) != 0 || len(completes) != 1 {
				t.Fatalf("after a %s change: %d maintenance and %d foreground calls", c.name, len(warms), len(completes))
			}
		})
	}
}

// Foreground input cancels a maintenance request in flight before its own
// call, and afterwards its own final request is the one replayed.
func TestPrewarmYieldsToForeground(t *testing.T) {
	f := newWarmFixture(t)
	if err := f.turn("first"); err != nil {
		t.Fatal(err)
	}
	at := f.idleSince()
	entered, cancelled := make(chan struct{}), make(chan error, 1)
	f.p.warm = func(ctx context.Context, _ provider.Request) (provider.Usage, error) {
		close(entered)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return provider.Usage{}, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- f.tick(at.Add(46 * time.Minute)) }()
	<-entered
	if err := f.turn("second"); err != nil {
		t.Fatalf("foreground after a maintenance request: %v", err)
	}
	if err := <-cancelled; err == nil {
		t.Fatal("maintenance request was not cancelled")
	}
	<-done
	completes, warms := f.p.calls()
	f.p.mu.Lock()
	overlap := f.p.overlap
	f.p.mu.Unlock()
	if overlap || len(completes) != 2 || len(warms) != 1 {
		t.Fatalf("overlap %v, %d foreground and %d maintenance calls", overlap, len(completes), len(warms))
	}
	if messages, err := f.e.Store.Messages(context.Background(), f.id); err != nil || len(messages) != 4 || messages[3].Text != "answer" {
		t.Fatalf("history after preemption: %d messages, %v", len(messages), err)
	}

	f.p.warm = nil
	req, next, ok := f.retained()
	if !ok || !reflect.DeepEqual(req, completes[1]) {
		t.Fatal("the preempting run's final request is not the one retained")
	}
	if err := f.tick(next.Add(46 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, warms = f.p.calls(); len(warms) != 2 || !reflect.DeepEqual(warms[1], completes[1]) {
		t.Fatalf("maintenance calls %d, want a replay of the newer final request", len(warms))
	}
}

// Only a completed foreground run arms maintenance: not a failed run, not
// Off, not On again, not a restart.
func TestPrewarmNeedsACompletedRunOfThisEpochAndProcess(t *testing.T) {
	ctx := context.Background()
	t.Run("failed-run", func(t *testing.T) {
		f := newWarmFixture(t)
		if err := f.turn("first"); err != nil {
			t.Fatal(err)
		}
		f.idleSince()
		f.p.reply = func(provider.Request) (provider.Result, error) {
			return provider.Result{}, errors.New("provider failed (provider_failed): down")
		}
		if err := f.turn("second"); err == nil {
			t.Fatal("provider failure not returned")
		}
		now := time.Now().UTC()
		_ = f.tick(now.Add(46 * time.Minute))
		_ = f.tick(now.Add(50 * time.Minute))
		if f.warms() != 0 {
			t.Fatalf("%d maintenance calls after a failed run", f.warms())
		}
	})
	t.Run("off-and-on", func(t *testing.T) {
		f := newWarmFixture(t)
		if err := f.turn("first"); err != nil {
			t.Fatal(err)
		}
		at := f.idleSince()
		if err := f.e.BeginResidentStop(ctx, f.id, 1); err != nil {
			t.Fatal(err)
		}
		_ = f.tick(at.Add(46 * time.Minute))
		if err := f.e.FinishResidentStop(ctx, f.id, 1); err != nil {
			t.Fatal(err)
		}
		_ = f.tick(at.Add(47 * time.Minute))
		if err := f.e.StartResident(ctx, f.id, 1); err != nil {
			t.Fatal(err)
		}
		_ = f.tick(at.Add(48 * time.Minute))
		if f.warms() != 0 {
			t.Fatalf("%d maintenance calls across Off and On", f.warms())
		}
		if err := f.turn("after on"); err != nil {
			t.Fatal(err)
		}
		if err := f.tick(f.idleSince().Add(46 * time.Minute)); err != nil || f.warms() != 1 {
			t.Fatalf("after a run of the new epoch: %v, %d calls", err, f.warms())
		}
	})
	t.Run("restart", func(t *testing.T) {
		f := newWarmFixture(t)
		if err := f.turn("first"); err != nil {
			t.Fatal(err)
		}
		at := f.idleSince()
		if err := errors.Join(f.e.Close(), f.e.Store.Close()); err != nil {
			t.Fatal(err)
		}
		f.open()
		if err := f.e.RecoverResident(ctx); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := f.retained(); ok {
			t.Fatal("a restarted engine retained a request")
		}
		_ = f.tick(at.Add(46 * time.Minute))
		_ = f.e.PrewarmResident(ctx)
		if f.warms() != 0 {
			t.Fatalf("%d maintenance calls after restart", f.warms())
		}
	})
}

func TestPrewarmOpus56LifecycleAndNoModelSwitchCarryover(t *testing.T) {
	ctx := context.Background()
	f := newWarmFixture(t)
	if err := f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-6", "high"); err != nil {
		t.Fatal(err)
	}
	view, err := f.e.ResidentSettings(ctx)
	if err != nil || view.Prewarm != "available" {
		t.Fatalf("settings prewarm = %q, err = %v", view.Prewarm, err)
	}
	if err := f.turn("hello on 5.6"); err != nil {
		t.Fatal(err)
	}
	req, at, ok := f.retained()
	if !ok || req.Model != "claude-opus-5-6" {
		t.Fatalf("retained ok=%v model=%q, want claude-opus-5-6", ok, req.Model)
	}
	if err := f.tick(at.Add(46 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	completes, warms := f.p.calls()
	if len(warms) != 1 || warms[0].Model != "claude-opus-5-6" || !reflect.DeepEqual(warms[0], completes[0]) {
		t.Fatalf("warms = %+v, completes = %+v", warms, completes)
	}
	// Switching conversation model back to 5.5 immediately drops the 5.6 warm candidate.
	if err := f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-5", "high"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := f.retained(); ok {
		t.Fatal("warm candidate survived conversation model switch 5.6 -> 5.5")
	}
	page, err := f.e.ResidentInspection(ctx)
	if err != nil || page.Prewarm != "waiting" || page.PrewarmNext != nil {
		t.Fatalf("inspection after switch = %q next=%v err=%v", page.Prewarm, page.PrewarmNext, err)
	}
	if err := f.tick(at.Add(92 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if f.warms() != 1 {
		t.Fatalf("model switch 5.6 -> 5.5 triggered warm: got %d", f.warms())
	}

	// Default model switch 5.5 -> 5.6 also drops any retained warm immediately.
	f2 := newWarmFixture(t)
	if err := f2.turn("hello on default 5.5"); err != nil {
		t.Fatal(err)
	}
	if err := f2.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-6", "high"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := f2.retained(); ok {
		t.Fatal("warm candidate survived default model switch 5.5 -> 5.6")
	}
	page2, err := f2.e.ResidentInspection(ctx)
	if err != nil || page2.Prewarm != "waiting" || page2.PrewarmNext != nil {
		t.Fatalf("inspection after default switch = %q next=%v err=%v", page2.Prewarm, page2.PrewarmNext, err)
	}
}

func TestPrewarmInFlightModelSwitchAndOverrideIsolation(t *testing.T) {
	ctx := context.Background()
	runHeldSwitch := func(t *testing.T, f *warmFixture, prompt string, switchFn func() error) {
		t.Helper()
		entered := make(chan struct{})
		release := make(chan struct{})
		f.p.reply = func(provider.Request) (provider.Result, error) {
			close(entered)
			<-release
			return provider.Result{Text: "answer", PrewarmBinding: "test-binding", Usage: &provider.Usage{Input: 20, Output: 5, TotalTokens: 6025, CacheRead: 6000}}, nil
		}
		done := make(chan error, 1)
		go func() { done <- f.turn(prompt) }()
		<-entered
		if err := switchFn(); err != nil {
			close(release)
			<-done
			t.Fatal(err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name     string
		setup    func(*warmFixture) error
		switchFn func(*warmFixture) error
	}{
		{
			name: "inherited-default-55-to-56",
			switchFn: func(f *warmFixture) error {
				return f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-6", "high")
			},
		},
		{
			name: "inherited-default-aba-55-56-55",
			switchFn: func(f *warmFixture) error {
				if err := f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-6", "high"); err != nil {
					return err
				}
				return f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-5", "high")
			},
		},
		{
			name: "inherited-conversation-55-to-56",
			switchFn: func(f *warmFixture) error {
				return f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-6", "high")
			},
		},
		{
			name: "explicit-conversation-aba-55-56-55",
			setup: func(f *warmFixture) error {
				return f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-5", "high")
			},
			switchFn: func(f *warmFixture) error {
				if err := f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-6", "high"); err != nil {
					return err
				}
				return f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-5", "high")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWarmFixture(t)
			if tc.setup != nil {
				if err := tc.setup(f); err != nil {
					t.Fatal(err)
				}
			}
			runHeldSwitch(t, f, "in-flight", func() error { return tc.switchFn(f) })
			if _, _, ok := f.retained(); ok {
				t.Fatal("in-flight turn re-armed warm candidate after model switch")
			}
			page, err := f.e.ResidentInspection(ctx)
			if err != nil || page.Prewarm != "waiting" || page.PrewarmNext != nil {
				t.Fatalf("inspection = %q next=%v err=%v, want waiting/nil", page.Prewarm, page.PrewarmNext, err)
			}
		})
	}

	t.Run("unrelated-default-change-keeps-explicit-override-warm", func(t *testing.T) {
		f := newWarmFixture(t)
		if err := f.e.SetConversationModel(ctx, f.id, "anthropic", "claude-opus-5-6", "high"); err != nil {
			t.Fatal(err)
		}
		// 1. In-flight turn on explicit override survives an unrelated default switch.
		runHeldSwitch(t, f, "override-in-flight", func() error {
			return f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-6", "max")
		})
		req, at, ok := f.retained()
		if !ok || req.Model != "claude-opus-5-6" || req.Thinking != "high" {
			t.Fatalf("retained after unrelated default switch: ok=%v model=%q thinking=%q", ok, req.Model, req.Thinking)
		}
		// 2. Retained warm on explicit override also survives another unrelated default switch and still fires.
		if err := f.e.SetDefaultModel(ctx, "anthropic", "claude-opus-5-5", "high"); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := f.retained(); !ok {
			t.Fatal("unrelated default switch dropped explicit-override warm")
		}
		if err := f.tick(at.Add(46 * time.Minute)); err != nil {
			t.Fatal(err)
		}
		if f.warms() != 1 {
			t.Fatalf("warms = %d, want 1", f.warms())
		}
	})
}
