package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func roleEngine(t *testing.T) (*Engine, *sql.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Config: Config{Provider: "default", Model: "parent", Thinking: "medium"}}
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		provider, model, ok := strings.Cut(selector, "/")
		if !ok {
			return "", "", errors.New("unknown model")
		}
		return provider, model, nil
	}
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	service, err := tasks.Open(tasks.Config{Path: path, Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	if err = e.ConfigureHarness(); err != nil {
		t.Fatal(err)
	}
	work, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { work.Close(); service.Close(); e.Close(); db.Close() })
	parent, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, work, parent
}

func spawnWithRole(t *testing.T, e *Engine, parent, args string) (tasks.Agent, error) {
	t.Helper()
	raw, err := e.taskCapability(context.Background(), parent, "agents.spawn", json.RawMessage(args))
	if err != nil {
		return tasks.Agent{}, err
	}
	var child tasks.Agent
	if err = json.Unmarshal(raw, &child); err != nil {
		t.Fatal(err)
	}
	return child, nil
}

func TestSpawnRoleAppliesDefaultsBriefAndOverrides(t *testing.T) {
	ctx := context.Background()
	e, work, parent := roleEngine(t)
	cwd := t.TempDir()
	harnessCall(t, e, parent, "harness.create", map[string]any{"entry": harness.Entry{ID: "worker", Kind: harness.Subagent, Title: "Worker",
		Content: "No commits. Reply with exit codes.", Model: "anthropic/opus", Thinking: "high", CWD: cwd}})
	harnessCall(t, e, parent, "harness.create", map[string]any{"global": true, "entry": harness.Entry{ID: "reviewer", Kind: harness.Subagent, Title: "Reviewer",
		Content: "Read-only. Verdict BLOCKING/NONBLOCKING in a file.", Model: "openai/astra"}})

	child, err := spawnWithRole(t, e, parent, `{"name":"w","prompt":"build it","role":"worker"}`)
	if err != nil || child.Model != "anthropic/opus" || child.Thinking != "high" {
		t.Fatalf("role defaults %+v %v", child, err)
	}
	var prompt string
	if err = work.QueryRow(`SELECT prompt FROM work WHERE conversation_id=?`, child.ID).Scan(&prompt); err != nil {
		t.Fatal(err)
	}
	if prompt != "[task from parent]\n\nRole \"worker\" (Worker, v1):\nNo commits. Reply with exit codes.\n\nTask:\nbuild it" {
		t.Fatalf("child brief %q", prompt)
	}
	config, err := e.modelConfig(ctx, child.ID)
	if want, _ := filepath.EvalSymlinks(cwd); err != nil || config.WorkingDirectory != want {
		t.Fatalf("role cwd %+v %v", config, err)
	}

	child, err = spawnWithRole(t, e, parent, `{"name":"w2","prompt":"build it","role":"worker","model":"kimi/k2","thinking":"low"}`)
	if err != nil || child.Model != "kimi/k2" || child.Thinking != "low" {
		t.Fatalf("explicit override %+v %v", child, err)
	}
	child, err = spawnWithRole(t, e, parent, `{"name":"r","prompt":"review it","role":"reviewer"}`)
	if err != nil || child.Model != "openai/astra" || child.Thinking != "medium" {
		t.Fatalf("global role with inherited thinking %+v %v", child, err)
	}

	harnessCall(t, e, parent, "harness.create", map[string]any{"entry": harness.Entry{ID: "note", Kind: harness.Prompt, Title: "Note", Content: "Be brief."}})
	for args, want := range map[string]string{
		`{"name":"m","prompt":"x","role":"missing"}`: `role "missing" not found`,
		`{"name":"p","prompt":"x","role":"note"}`:    "not subagent",
		`{"name":"e","prompt":"","role":"worker"}`:   "prompt required",
		`{"name":"c","prompt":"x","cwd":"relative"}`: "cwd must be absolute",
	} {
		if _, err = spawnWithRole(t, e, parent, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", args, err)
		}
	}
	children, err := e.Tasks.Collect(ctx, parent)
	if err != nil || len(children) != 3 {
		t.Fatalf("rejected spawns admitted work %+v %v", children, err)
	}
}

func TestRoleUpdateVersionConflictAndLocalShadowsGlobal(t *testing.T) {
	e, _, parent := roleEngine(t)
	role := harness.Entry{ID: "reviewer", Kind: harness.Subagent, Title: "Reviewer", Content: "Read-only.", Model: "openai/astra"}
	harnessCall(t, e, parent, "harness.create", map[string]any{"global": true, "entry": role})
	role.Model = "anthropic/fable"
	harnessCall(t, e, parent, "harness.create", map[string]any{"entry": role})
	child, err := spawnWithRole(t, e, parent, `{"name":"r","prompt":"x","role":"reviewer"}`)
	if err != nil || child.Model != "anthropic/fable" {
		t.Fatalf("local role must shadow global %+v %v", child, err)
	}
	role.Content = "Read-only; verdict file."
	raw, _ := json.Marshal(map[string]any{"entry": role, "expected_version": 2})
	if _, err = e.harnessCapability(context.Background(), parent, "harness.update", raw); !errors.Is(err, harness.ErrConflict) {
		t.Fatalf("stale role update: %v", err)
	}
	harnessCall(t, e, parent, "harness.update", map[string]any{"entry": role, "expected_version": 1})
	if _, err = spawnWithRole(t, e, parent, `{"name":"r2","prompt":"x","role":"reviewer"}`); err != nil {
		t.Fatal(err)
	}
}
