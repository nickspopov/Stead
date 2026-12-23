package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type sessionTestProvider func(context.Context, provider.Request) (provider.Result, error)

func (p sessionTestProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	return p(ctx, r)
}

func sessionEngine(t *testing.T) *Engine {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Config: Config{Provider: "fixture", Model: "default"},
		ResolveModel: func(_ context.Context, selector string) (string, string, error) {
			if selector == "fixture/default" {
				return "fixture", "default", nil
			}
			if selector != "fixture/alternate" {
				return "", "", errors.New("unsupported model")
			}
			return "fixture", "alternate", nil
		},
		ValidateModel: func(_ context.Context, p, m, thinking string) error {
			if p != "fixture" || (m != "default" && m != "alternate") || (thinking != "" && thinking != "high") {
				return errors.New("unsupported selection")
			}
			return nil
		},
	}
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e, DeleteConversation: e.DeleteAgentConversation})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	if err = e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(); e.Close(); db.Close() })
	return e
}
func sessionCall(t *testing.T, e *Engine, caller, method string, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.sessionCapability(context.Background(), caller, method, raw)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func managedRoot(t *testing.T, e *Engine, name string) sessions.Session {
	t.Helper()
	item, err := e.Sessions.Create(context.Background(), sessions.CreateOptions{Name: name, CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func ownedRoot(t *testing.T, e *Engine, creator, name string) sessions.Session {
	t.Helper()
	item, err := e.Sessions.Create(context.Background(), sessions.CreateOptions{CreatorID: creator, Name: name, CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestSessionAdapterCatalogSelectionAndRootAuthorization(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	caller, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	raw := sessionCall(t, e, caller, "sessions.create", map[string]any{"name": "research", "model": "fixture/alternate", "thinking": "high", "cwd": dir})
	var result struct {
		Session sessions.Session `json:"session"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	item := result.Session
	config, err := e.modelConfig(ctx, item.ID)
	realDir, _ := filepath.EvalSymlinks(dir)
	if err != nil || config.Provider != "fixture" || config.Model != "alternate" || config.Thinking != "high" || config.WorkingDirectory != realDir {
		t.Fatalf("catalog selection not authoritative %+v %v", config, err)
	}
	// A stale child-style sidecar must not override a managed root catalog.
	if err = e.Store.PutState(ctx, "model/"+item.ID, json.RawMessage(`{"provider":"wrong","model":"wrong"}`)); err != nil {
		t.Fatal(err)
	}
	config, err = e.modelConfig(ctx, item.ID)
	if err != nil || config.Model != "alternate" {
		t.Fatalf("root sidecar overrode catalog %+v %v", config, err)
	}
	children, err := e.Tasks.Spawn(ctx, caller, "child", "do not execute")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.sessionCapability(ctx, children.ID, "sessions.list", json.RawMessage(`{}`)); err == nil {
		t.Fatal("child listed roots")
	}
	if _, err = e.sessionCapability(ctx, "unregistered", "sessions.list", json.RawMessage(`{}`)); err == nil {
		t.Fatal("fake caller authenticated by missing task row")
	}
	if _, err = e.sessionCapability(ctx, caller, "sessions.create", json.RawMessage(`{"name":"bad","unknown":true}`)); err == nil {
		t.Fatal("unknown argument accepted")
	}
	if _, err = e.sessionCapability(ctx, caller, "sessions.create", json.RawMessage(`{"name":"bad","model":"unsupported"}`)); err == nil {
		t.Fatal("invalid model admitted")
	}
	all, err := e.Sessions.List(ctx, false)
	if err != nil || len(all) != 1 {
		t.Fatalf("invalid selection created root %+v %v", all, err)
	}
	if err = e.RequireSessionAdmission(ctx, caller); err != nil {
		t.Fatalf("legacy root rejected %v", err)
	}
}

func TestSessionAdapterDeleteCancelsJobsChildrenAndPurgesRoot(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	caller := managedRoot(t, e, "controller")
	target := ownedRoot(t, e, caller.ID, "target")
	child, err := e.Tasks.Spawn(ctx, target.ID, "child", "never execute")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Tasks.Schedule(ctx, tasks.JobSpec{Name: "later", Prompt: "never execute", ConversationID: target.ID, Destination: target.ID, Timezone: "UTC", Kind: "once", At: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Tasks.Schedule(ctx, tasks.JobSpec{Name: "owner-heartbeat", Prompt: "never execute", ConversationID: target.ID, Destination: target.ID, Timezone: "UTC", Source: "user", Kind: "heartbeat", Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Append(ctx, target.ID, store.Message{Role: "user", Text: "private target history"}); err != nil {
		t.Fatal(err)
	}
	dumps := writeRequestDumps(t, e, target.ID, caller.ID)
	sessionCall(t, e, caller.ID, "sessions.delete", map[string]any{"id": target.ID})
	assertRequestDumps(t, dumps, map[string]bool{target.ID: false, caller.ID: true})
	if _, err = e.Store.Messages(ctx, target.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("root history retained: %v", err)
	}
	item, err := e.Sessions.Get(ctx, target.ID)
	if err != nil || item.Status != "deleted" || item.Name != "" {
		t.Fatalf("tombstone %+v %v", item, err)
	}
	if err = e.RequireSessionAdmission(ctx, target.ID); !errors.Is(err, sessions.ErrDeleted) {
		t.Fatalf("tombstone admitted %v", err)
	}
	if _, err = e.modelConfig(ctx, target.ID); !errors.Is(err, sessions.ErrDeleted) {
		t.Fatalf("deleted config defaulted %v", err)
	}
	observed, err := e.Tasks.Observe(ctx, target.ID, child.ID)
	if err != nil || observed.Status != "cancelled" {
		t.Fatalf("child active %+v %v", observed, err)
	}
	jobs, err := e.Tasks.Jobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if job.ConversationID != target.ID {
			continue
		}
		if !job.Cancelled {
			t.Fatalf("job not cancelled %+v", job)
		}
	}
	if _, err = e.Store.Messages(ctx, caller.ID); err != nil {
		t.Fatalf("unrelated root deleted %v", err)
	}
	if _, err = e.sessionCapability(ctx, caller.ID, "sessions.delete", json.RawMessage(`{"id":"`+caller.ID+`"}`)); err == nil {
		t.Fatal("synchronous self delete accepted")
	}
}

func TestSessionAdapterDeleteCancelsRunningProviderBeforePurge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := sessionEngine(t)
	controller := managedRoot(t, e, "controller")
	target := ownedRoot(t, e, controller.ID, "running")
	started := make(chan struct{})
	e.Provider = sessionTestProvider(func(ctx context.Context, _ provider.Request) (provider.Result, error) {
		close(started)
		<-ctx.Done()
		return provider.Result{}, ctx.Err()
	})
	done := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, target.ID, "hold"); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("provider not started")
	}
	raw, _ := json.Marshal(map[string]string{"id": target.ID})
	if _, err := e.sessionCapability(ctx, controller.ID, "sessions.delete", raw); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run not cancelled %v", err)
		}
	case <-ctx.Done():
		t.Fatal("deletion deadlocked active provider")
	}
	if _, err := e.Store.Messages(ctx, target.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("purge incomplete %v", err)
	}
	if _, err := e.Respond(ctx, target.ID, "resurrect"); !errors.Is(err, sessions.ErrDeleted) {
		t.Fatalf("deleted run admitted %v", err)
	}
}

func TestSessionAdapterRealKernelUsesSelectedRootCWD(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx := context.Background()
	e := sessionEngine(t)
	e.Config.Python = python
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e.Config.KernelScript = script
	target := managedRoot(t, e, "cwd")
	e.Provider = sessionTestProvider(func(_ context.Context, request provider.Request) (provider.Result, error) {
		last := request.Messages[len(request.Messages)-1]
		if last.Role == "tool" {
			if !strings.Contains(last.Text, target.CWD) {
				t.Fatalf("kernel ran in wrong cwd: %s", last.Text)
			}
			return provider.Result{Text: "cwd confirmed"}, nil
		}
		return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cwd", Name: "python_repl", Arguments: json.RawMessage(`{"code":"import os; print(os.getcwd())"}`)}}}, nil
	})
	answer, err := e.Respond(ctx, target.ID, "inspect cwd")
	if err != nil || answer != "cwd confirmed" {
		t.Fatalf("cwd journey: %q %v", answer, err)
	}
}

func TestSessionAdapterWaiterCannotRunAfterDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e := sessionEngine(t)
	controller := managedRoot(t, e, "controller")
	target := ownedRoot(t, e, controller.ID, "target")
	s := e.get(target.ID)
	s.gate <- struct{}{}
	entered := make(chan struct{})
	e.Provider = sessionTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		close(entered)
		return provider.Result{Text: "must not run"}, nil
	})
	waiterDone := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, target.ID, "late waiter"); waiterDone <- err }()
	deleteDone := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(map[string]string{"id": target.ID})
		_, err := e.sessionCapability(ctx, controller.ID, "sessions.delete", raw)
		deleteDone <- err
	}()
	// Wait on durable deleting publication, not elapsed time or provider polling.
	// This read-only fixture loop is bounded by ctx and a test ticker.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		item, err := e.Sessions.Get(ctx, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Status == "deleting" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("deleting state not published")
		}
	}
	<-s.gate
	select {
	case err := <-waiterDone:
		if !errors.Is(err, sessions.ErrDeleting) && !errors.Is(err, sessions.ErrDeleted) && !errors.Is(err, context.Canceled) {
			t.Fatalf("late waiter result %v", err)
		}
	case <-ctx.Done():
		t.Fatal("waiter did not settle")
	}
	select {
	case err := <-deleteDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("delete did not settle")
	}
	select {
	case <-entered:
		t.Fatal("waiting provider ran after deletion")
	default:
	}
}

func TestSessionAdapterRootPeerCallbacksPreserveLegacyAndRejectDeleted(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	legacy, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	managed := managedRoot(t, e, "managed")
	deleted := managedRoot(t, e, "deleted")
	if _, err = e.Sessions.Delete(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	allowed, err := e.RootSessionPeers(ctx, legacy, managed.ID)
	if err != nil || !allowed {
		t.Fatalf("legacy peers denied %v %v", allowed, err)
	}
	for _, id := range []string{deleted.ID, "unknown", legacy} {
		allowed, err = e.RootSessionPeers(ctx, legacy, id)
		if err != nil || allowed {
			t.Fatalf("invalid peer %q accepted %v %v", id, allowed, err)
		}
	}
	peers, err := e.ListRootSessionPeers(ctx, legacy)
	if err != nil || len(peers) != 1 || peers[0] != managed.ID {
		t.Fatalf("peer list %+v %v", peers, err)
	}
}

func TestSessionAdapterCreateInheritsCallingRootSelectionAndCWD(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	caller, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "alternate-parent", Provider: "fixture", Model: "alternate", Thinking: "high", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	raw := sessionCall(t, e, caller.ID, "sessions.create", map[string]any{"name": "inherited"})
	var result struct {
		Session sessions.Session `json:"session"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	inherited := result.Session
	if inherited.Provider != caller.Provider || inherited.Model != caller.Model || inherited.Thinking != caller.Thinking || inherited.CWD != caller.CWD {
		t.Fatalf("root defaults replaced caller selection: parent=%+v created=%+v", caller, inherited)
	}
}

func TestSessionAdapterRootMutationsRequireCreator(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	creator := managedRoot(t, e, "creator")
	foreign := managedRoot(t, e, "foreign")
	owned := ownedRoot(t, e, creator.ID, "owned")
	for _, target := range []sessions.Session{foreign, owned} {
		caller := foreign.ID
		if target.ID == foreign.ID {
			caller = creator.ID
		}
		for _, method := range []string{"sessions.rename", "sessions.delete"} {
			raw, _ := json.Marshal(map[string]string{"id": target.ID, "name": "forbidden"})
			if _, err := e.sessionCapability(ctx, caller, method, raw); err == nil {
				t.Fatalf("%s allowed foreign mutation by %s", method, caller)
			}
		}
		item, err := e.Sessions.RequireActive(ctx, target.ID)
		if err != nil || item.Name != target.Name {
			t.Fatalf("foreign mutation changed state %+v %v", item, err)
		}
	}
	sessionCall(t, e, owned.ID, "sessions.rename", map[string]any{"id": owned.ID, "name": "self-renamed"})
	sessionCall(t, e, creator.ID, "sessions.rename", map[string]any{"id": owned.ID, "name": "creator-renamed"})
	// creator_id is not an accepted model argument and cannot be forged.
	raw, _ := json.Marshal(map[string]string{"name": "forged", "creator_id": foreign.ID})
	if _, err := e.sessionCapability(ctx, creator.ID, "sessions.create", raw); err == nil {
		t.Fatal("creator ID accepted from model")
	}
	createdRaw := sessionCall(t, e, creator.ID, "sessions.create", map[string]any{"name": "rpc-owned"})
	var created struct {
		Session sessions.Session `json:"session"`
	}
	if err := json.Unmarshal(createdRaw, &created); err != nil {
		t.Fatal(err)
	}
	if created.Session.CreatorID != creator.ID {
		t.Fatalf("host creator not bound %+v", created)
	}
	sessionCall(t, e, creator.ID, "sessions.delete", map[string]any{"id": created.Session.ID})
	sessionCall(t, e, creator.ID, "sessions.delete", map[string]any{"id": created.Session.ID})
	if _, err := e.Sessions.Delete(ctx, foreign.ID); err != nil {
		t.Fatalf("explicit operator API cannot delete foreign root %v", err)
	}
}

func TestSessionAdapterChildDeletionPurgesSubtreeHistoryAndRetries(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	parent := managedRoot(t, e, "parent")
	child, err := e.Tasks.Spawn(ctx, parent.ID, "child", "private child prompt")
	if err != nil {
		t.Fatal(err)
	}
	descendant, err := e.Tasks.Spawn(ctx, child.ID, "descendant", "private descendant prompt")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.DeleteAgentConversation(ctx, parent.ID); err == nil {
		t.Fatal("child callback deleted root")
	}
	if err = e.DeleteAgentConversation(ctx, child.ID); err == nil {
		t.Fatal("child callback bypassed task tombstone")
	}
	for _, id := range []string{child.ID, descendant.ID} {
		if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: "private child history"}); err != nil {
			t.Fatal(err)
		}
	}
	dumps := writeRequestDumps(t, e, child.ID, descendant.ID, parent.ID)
	if err = e.Tasks.Delete(ctx, parent.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	assertRequestDumps(t, dumps, map[string]bool{child.ID: false, descendant.ID: false, parent.ID: true})
	for _, id := range []string{child.ID, descendant.ID} {
		if _, err = e.Store.Messages(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("retained child history %s: %v", id, err)
		}
		if err = e.Tasks.RequireActive(ctx, id); !errors.Is(err, tasks.ErrRecipientCancelled) {
			t.Fatalf("deleted child admitted %v", err)
		}
		if err = e.DeleteAgentConversation(ctx, id); err != nil {
			t.Fatalf("purge retry failed %v", err)
		}
	}
	if err = e.Tasks.Delete(ctx, parent.ID, child.ID); err != nil {
		t.Fatalf("task delete retry failed %v", err)
	}
	if _, err = e.Store.Messages(ctx, parent.ID); err != nil {
		t.Fatalf("parent history deleted %v", err)
	}
}

func TestArchiveCannotResume(t *testing.T) {
	e := sessionEngine(t)
	if err := e.RequireSessionAdmission(context.Background(), store.ArchiveConversationID("old")); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatal(err)
	}
}

func TestSessionAdapterAdmissionDeniesClosedEngine(t *testing.T) {
	e := sessionEngine(t)
	root := managedRoot(t, e, "root")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.RequireSessionAdmission(context.Background(), root.ID); err == nil {
		t.Fatal("closed engine admitted session work")
	}
}

func writeRequestDumps(t *testing.T, e *Engine, ids ...string) map[string]string {
	t.Helper()
	e.Config.RequestDumps = t.TempDir()
	paths := map[string]string{}
	for _, id := range ids {
		paths[id] = provider.RequestDumpPath(e.Config.RequestDumps, id)
		if err := os.WriteFile(paths[id], []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func assertRequestDumps(t *testing.T, paths map[string]string, kept map[string]bool) {
	t.Helper()
	for id, want := range kept {
		if _, err := os.Stat(paths[id]); (err == nil) != want {
			t.Fatalf("request dump of %s kept=%v want %v (%v)", id, err == nil, want, err)
		}
	}
}

func TestContextDumpRejectsClaudeCLI(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	id, err := e.Store.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writeRequestDumps(t, e, id)
	raw, err := e.capability(ctx, id, "context.dump", nil)
	if err != nil || !strings.Contains(string(raw), id+".json") {
		t.Fatalf("dump path %s %v", raw, err)
	}
	e.Config.Provider = provider.ClaudeCLIProvider
	if _, err = e.capability(ctx, id, "context.dump", nil); err == nil || !strings.Contains(err.Error(), "claude-cli") {
		t.Fatalf("claude-cli dump %v", err)
	}
}

// A deleted root that had to leave the full catalog is still refused, and not
// taken for a conversation from before the catalog.
func TestDeletedRootOutsideTheFullCatalogStaysDeleted(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	caller := managedRoot(t, e, "controller")
	target := ownedRoot(t, e, caller.ID, "target")
	sessionCall(t, e, caller.ID, "sessions.delete", map[string]any{"id": target.ID})
	raw, err := e.Store.GetState(ctx, sessions.CatalogKey)
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Schema   int                `json:"schema"`
		Sessions []sessions.Session `json:"sessions"`
	}
	if err = json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Second)
	for i := len(catalog.Sessions); i < sessions.MaxSessions; i++ {
		catalog.Sessions = append(catalog.Sessions, sessions.Session{ID: fmt.Sprintf("%032x", i), Status: "deleted", CreatedAt: now, UpdatedAt: now})
	}
	if raw, err = json.Marshal(catalog); err != nil {
		t.Fatal(err)
	}
	if err = e.Store.PutState(ctx, sessions.CatalogKey, raw); err != nil {
		t.Fatal(err)
	}
	managedRoot(t, e, "one more")
	if raw, err = e.Store.GetState(ctx, sessions.CatalogKey); err != nil || strings.Contains(string(raw), target.ID) {
		t.Fatalf("the longest deleted root is still in the full catalog: %v", err)
	}
	if err = e.RequireSessionAdmission(ctx, target.ID); !errors.Is(err, sessions.ErrDeleted) {
		t.Fatalf("admission: %v", err)
	}
	if _, err = e.modelConfig(ctx, target.ID); !errors.Is(err, sessions.ErrDeleted) {
		t.Fatalf("model config: %v", err)
	}
	if peers, err := e.RootSessionPeers(ctx, caller.ID, target.ID); err != nil || peers {
		t.Fatalf("peers %v %v", peers, err)
	}
	// Only its creator may repeat the deletion.
	sessionCall(t, e, caller.ID, "sessions.delete", map[string]any{"id": target.ID})
	other := managedRoot(t, e, "other")
	if _, err = e.sessionCapability(ctx, other.ID, "sessions.delete", json.RawMessage(`{"id":"`+target.ID+`"}`)); err == nil {
		t.Fatal("a foreign root deleted it")
	}
}
