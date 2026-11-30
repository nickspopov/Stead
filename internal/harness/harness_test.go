package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

type skillCheck struct{}

func (skillCheck) ValidateReference(_ context.Context, ref string) error {
	if ref != "installed/test" {
		return errors.New("missing skill")
	}
	return nil
}

func setup(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "history.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	h, err := New(s, skillCheck{})
	if err != nil {
		t.Fatal(err)
	}
	return h, s
}
func view(t *testing.T, s *Service, id string, global bool) *View {
	t.Helper()
	v, err := s.View(id, global)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func prompt(id, text string) Entry { return Entry{ID: id, Kind: Prompt, Title: id, Content: text} }
func TestScopedCRUDAndStateAuthority(t *testing.T) {
	ctx := context.Background()
	s, db := setup(t)
	a, b := view(t, s, "a", false), view(t, s, "b", false)
	global := view(t, s, "a", true)
	for _, v := range []*View{a, b, global} {
		if _, err := v.Create(ctx, prompt("same", v.key)); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []*View{a, b, global} {
		e, err := v.Get(ctx, "same")
		if err != nil || e.Content != v.key {
			t.Fatalf("scope leaked: %#v %v", e, err)
		}
	}
	e, err := a.Get(ctx, "same")
	if err != nil {
		t.Fatal(err)
	}
	e.Content = "updated"
	if _, err = a.Update(ctx, e, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	e, err = a.Update(ctx, e, 1)
	if err != nil || e.Version != 2 {
		t.Fatalf("update: %#v %v", e, err)
	}
	hits, err := a.Search(ctx, "UPDATED", Prompt, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search: %#v %v", hits, err)
	}
	overview, err := a.Overview(ctx, 10)
	if err != nil || !strings.Contains(overview, "local:same") {
		t.Fatalf("overview: %s %v", overview, err)
	}
	reopened, err := New(db, skillCheck{})
	if err != nil {
		t.Fatal(err)
	}
	if e, err = view(t, reopened, "a", false).Get(ctx, "same"); err != nil || e.Content != "updated" {
		t.Fatalf("reopen: %#v %v", e, err)
	}
	// Corrupt authoritative state must not be silently reset or overwritten.
	if err = db.PutState(ctx, a.key, json.RawMessage(`{"schema":99}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = a.List(ctx); err == nil {
		t.Fatal("invalid state silently ignored")
	}
	if _, err := a.Create(ctx, prompt("new", "no")); err == nil {
		t.Fatal("invalid document overwritten")
	}
}
func TestValidationSkillsAndSessionIDs(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	v := view(t, s, "../../global", false)
	if strings.Contains(v.key, "..") || v.global {
		t.Fatal("unsafe scoped path")
	}
	if _, err := s.View("", false); err == nil {
		t.Fatal("implicit local scope accepted")
	}
	invalid := []Entry{prompt("bad/id", "x"), prompt("empty", ""), {ID: "fact", Kind: "memory", Title: "fact", Content: "secret"}, {ID: "skill", Kind: Skill, Title: "skill", Content: "source", SkillReference: "installed/test"}, {ID: "skill", Kind: Skill, Title: "skill", SkillReference: "missing"}}
	for _, e := range invalid {
		if _, err := v.Create(ctx, e); err == nil {
			t.Fatalf("invalid accepted: %#v", e)
		}
	}
	if _, err := v.Create(ctx, Entry{ID: "skill", Kind: Skill, Title: "skill", SkillReference: "installed/test"}); err != nil {
		t.Fatal(err)
	}
	e, err := v.Create(ctx, prompt("delete", "yes"))
	if err != nil {
		t.Fatal(err)
	}
	if err = v.Delete(ctx, e.ID, 9); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = v.Delete(ctx, e.ID, e.Version); err != nil {
		t.Fatal(err)
	}
	if _, err = v.Get(ctx, e.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
func TestGoalExplicitLifecycleAndFailureRollback(t *testing.T) {
	ctx := context.Background()
	s, db := setup(t)
	v := view(t, s, "a", false)
	if g, err := v.GoalGet(ctx); g != nil || err != nil {
		t.Fatalf("initial %#v %v", g, err)
	}
	if _, err := v.GoalCreate(ctx, "work", 100, false); err == nil {
		t.Fatal("automatic goal accepted")
	}
	if _, err := view(t, s, "a", true).GoalCreate(ctx, "work", 100, true); err == nil {
		t.Fatal("global goal accepted")
	}
	if _, err := v.GoalCreate(ctx, "work", -1, true); err == nil {
		t.Fatal("negative budget accepted")
	}
	if _, err := v.GoalCreate(ctx, "work", 100, true); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GoalCreate(ctx, "overwrite", 100, true); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	g, err := v.GoalAccount(ctx, 120, 1)
	if err != nil || g.TokensUsed != 120 || g.Turns != 1 {
		t.Fatalf("usage %#v %v", g, err)
	}
	if _, err = v.GoalComplete(ctx, false); err == nil {
		t.Fatal("unachieved goal completed")
	}
	reopened, err := New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err = view(t, reopened, "a", false).GoalGet(ctx)
	if err != nil || g.Status != "active" || g.TokensUsed != 120 {
		t.Fatalf("persisted %#v %v", g, err)
	}
	other := view(t, s, "b", false)
	if g, err := other.GoalGet(ctx); g != nil || err != nil {
		t.Fatal("goal leaked")
	}
	g, err = v.GoalComplete(ctx, true)
	if err != nil || g.CompletedAt == nil || g.Status != "completed" {
		t.Fatalf("complete %#v %v", g, err)
	}
	if _, err = v.GoalAccount(ctx, 1, 0); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = v.GoalComplete(ctx, true); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = v.GoalCreate(ctx, "next", 0, true); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = v.GoalAccount(canceled, 2, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	g, _ = v.GoalGet(ctx)
	if g.TokensUsed != 0 {
		t.Fatal("cancel changed goal")
	}
	if err = db.PutState(ctx, v.key, json.RawMessage(`{"schema":99}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = v.GoalGet(ctx); err == nil {
		t.Fatal("corrupt state accepted")
	}
}
func TestConcurrentOperationsAndWriteFailures(t *testing.T) {
	ctx := context.Background()
	s, db := setup(t)
	v := view(t, s, "a", false)
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := v.Create(ctx, prompt(fmt.Sprintf("id%d", i), "text"))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if entries, _ := v.List(ctx); len(entries) != 10 {
		t.Fatal("lost concurrent entries")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GoalCreate(ctx, "must fail", 1, true); err == nil {
		t.Fatal("closed store write succeeded")
	}
}

func TestPromptSnapshotNoMixedScope(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	local, other, global := view(t, s, "a", false), view(t, s, "b", false), view(t, s, "a", true)
	for _, item := range []struct {
		v *View
		e Entry
	}{{local, prompt("local", "A-only secret")}, {other, prompt("other", "B-only secret")}, {global, prompt("global", "Shared instruction")}, {local, Entry{ID: "template", Kind: Subagent, Title: "Template", Content: "Deferred template"}}} {
		if _, err := item.v.Create(ctx, item.e); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.PromptSnapshot(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	e, err := local.Get(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	e.Content = "Later instruction"
	if _, err = local.Update(ctx, e, e.Version); err != nil {
		t.Fatal(err)
	}
	text := before.Text
	if !strings.Contains(text, "A-only secret") || !strings.Contains(text, "Shared instruction") || strings.Contains(text, "Later instruction") || strings.Contains(text, "B-only secret") || strings.Contains(text, "Deferred template") {
		t.Fatalf("mixed snapshot/scope: %s", text)
	}
	after, err := s.PromptSnapshot(ctx, "a")
	if err != nil || after.Revision == before.Revision || !strings.Contains(after.Text, "Later instruction") {
		t.Fatalf("snapshot did not advance: %#v %v", after, err)
	}
	if _, err = local.Create(ctx, Entry{ID: "role", Kind: Subagent, Title: "Role", Content: "Another template"}); err != nil {
		t.Fatal(err)
	}
	if unchanged, err := s.PromptSnapshot(ctx, "a"); err != nil || unchanged != after {
		t.Fatalf("a non-prompt entry changed the snapshot: %#v %v", unchanged, err)
	}
	text, err = s.Prompt(ctx, "fresh")
	if err != nil || strings.Contains(text, "A-only secret") || strings.Contains(text, "Later instruction") || !strings.Contains(text, "Shared instruction") {
		t.Fatalf("new session leaked: %s %v", text, err)
	}
}

type failingStore struct {
	StateStore
	fail bool
}

func (s *failingStore) PutState(ctx context.Context, key string, value json.RawMessage) error {
	if s.fail {
		return errors.New("injected write failure")
	}
	return s.StateStore.PutState(ctx, key, value)
}
func TestAtomicPersistenceFailureAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &failingStore{StateStore: db}
	s, err := New(wrapped, skillCheck{})
	if err != nil {
		t.Fatal(err)
	}
	v := view(t, s, "owner", false)
	if _, err = v.Create(ctx, prompt("kept", "before")); err != nil {
		t.Fatal(err)
	}
	wrapped.fail = true
	if _, err = v.Update(ctx, prompt("kept", "after"), 1); err == nil {
		t.Fatal("failed write reported success")
	}
	if e, err := v.Get(ctx, "kept"); err != nil || e.Content != "before" || e.Version != 1 {
		t.Fatalf("partial edit: %#v %v", e, err)
	}
	if _, err = v.GoalCreate(ctx, "must fail", 10, true); err == nil {
		t.Fatal("failed goal write reported success")
	}
	if g, err := v.GoalGet(ctx); err != nil || g != nil {
		t.Fatalf("failed goal retained %#v %v", g, err)
	}
	wrapped.fail = false
	if _, err = v.Update(ctx, prompt("kept", "after"), 1); err != nil {
		t.Fatal(err)
	}
	if _, err = v.GoalCreate(ctx, "persist", 10, true); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err = New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	v = view(t, s, "owner", false)
	e, err := v.Get(ctx, "kept")
	if err != nil || e.Content != "after" || e.Version != 2 {
		t.Fatalf("reopen entry %#v %v", e, err)
	}
	g, err := v.GoalGet(ctx)
	if err != nil || g.Objective != "persist" {
		t.Fatalf("reopen goal %#v %v", g, err)
	}
}
func TestBoundsAndUnknownFieldsFailClosed(t *testing.T) {
	ctx := context.Background()
	s, db := setup(t)
	v := view(t, s, "a", false)
	for i := 0; i < 20; i++ {
		before, err := v.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = v.Create(ctx, prompt(fmt.Sprintf("entry%d", i), strings.Repeat("x", MaxEntryChars)))
		if err != nil {
			after, listErr := v.List(ctx)
			if listErr != nil || len(after) != len(before) {
				t.Fatal("oversized state partially persisted")
			}
			break
		}
		if i == 19 {
			t.Fatal("document byte limit not enforced")
		}
	}
	if _, err := s.View("a", false); err != nil {
		t.Fatal(err)
	}
	if err := db.PutState(ctx, v.key, json.RawMessage(`{"schema":1,"entries":[],"refinements":[]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.List(ctx); err != nil {
		t.Fatalf("retired refinements field rejected: %v", err)
	}
	if err := db.PutState(ctx, v.key, json.RawMessage(`{"schema":1,"entries":[],"unknownSetting":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(ctx, "a"); err == nil {
		t.Fatal("invalid operational settings silently ignored")
	}
	if _, err := v.GoalCreate(ctx, "do not reset", 1, true); err == nil {
		t.Fatal("invalid authoritative state overwritten")
	}
}

func TestGoalClearRetainsCancelledAuditAndRequiresOwnerRequest(t *testing.T) {
	ctx := context.Background()
	s, db := setup(t)
	v := view(t, s, "owner", false)
	if _, err := v.GoalClear(ctx, true); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := v.GoalCreate(ctx, "cancel requested work", 100, true); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GoalAccount(ctx, 12, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := v.GoalClear(ctx, false); err == nil {
		t.Fatal("automatic clear accepted")
	}
	cancelled, err := v.GoalClear(ctx, true)
	if err != nil || cancelled.Status != "cancelled" || cancelled.CancelledAt == nil || cancelled.CompletedAt != nil || cancelled.TokensUsed != 12 || cancelled.Turns != 2 {
		t.Fatalf("cancelled audit %#v %v", cancelled, err)
	}
	restarted, err := New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err := view(t, restarted, "owner", false).GoalGet(ctx)
	if err != nil || again.Status != "cancelled" || again.CancelledAt == nil || again.ID != cancelled.ID {
		t.Fatalf("restart cancellation %#v %v", again, err)
	}
	if _, err = v.GoalComplete(ctx, true); !errors.Is(err, ErrConflict) {
		t.Fatal("cancelled marked achieved", err)
	}
	if _, err = v.GoalClear(ctx, true); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	replacement, err := v.GoalCreate(ctx, "new explicit request", 100, true)
	if err != nil || replacement.ID == cancelled.ID || replacement.CancelledAt != nil || replacement.TokensUsed != 0 {
		t.Fatalf("new goal %#v %v", replacement, err)
	}
}

func TestSubagentSpawnDefaultsValidated(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	v := view(t, s, "a", false)
	role := Entry{ID: "worker", Kind: Subagent, Title: "Worker", Content: "No commits.", Model: "anthropic/opus", Thinking: "high", CWD: "/tmp"}
	created, err := v.Create(ctx, role)
	if err != nil || created.Model != role.Model || created.Thinking != role.Thinking || created.CWD != role.CWD {
		t.Fatalf("subagent defaults %#v %v", created, err)
	}
	for _, bad := range []Entry{
		{ID: "p", Kind: Prompt, Title: "P", Content: "x", Model: "anthropic/opus"},
		{ID: "s", Kind: Skill, Title: "S", SkillReference: "installed/test", CWD: "/tmp"},
		{ID: "rel", Kind: Subagent, Title: "R", Content: "x", CWD: "relative/dir"},
	} {
		if _, err = v.Create(ctx, bad); err == nil {
			t.Fatalf("invalid entry accepted %#v", bad)
		}
	}
}
