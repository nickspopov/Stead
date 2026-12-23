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

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func taskEngine(t *testing.T) *Engine {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &Engine{Store: db, Config: Config{Provider: "default", Model: "parent", Thinking: "medium"}}

	e.ValidateModel = func(_ context.Context, provider, model, thinking string) error {
		if thinking == "unbounded" {
			return errors.New("unsupported thinking for selected model")
		}
		return nil
	}
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	e.Tasks = service
	t.Cleanup(func() { service.Close(); e.Close() })
	return e
}

func TestAgentSelectionValidatedPersistedAndInherited(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e.ResolveModel = func(_ context.Context, selector string) (string, string, error) {
		calls++
		if selector != "alternate/child" {
			return "", "", errors.New("unknown model")
		}
		return "alternate", "child", nil
	}
	raw, err := e.taskCapability(ctx, parent, "agents.spawn", json.RawMessage(`{"name":"worker","prompt":"synthetic","model":"alternate/child","thinking":"high"}`))
	if err != nil {
		t.Fatal(err)
	}
	var child tasks.Agent
	if err = json.Unmarshal(raw, &child); err != nil {
		t.Fatal(err)
	}
	if child.ID == "" || child.Model != "alternate/child" || child.Thinking != "high" || calls != 1 {
		t.Fatalf("selection %+v calls=%d", child, calls)
	}
	grandchild, err := e.Tasks.Spawn(ctx, child.ID, "nested", "synthetic nested")
	if err != nil {
		t.Fatal(err)
	}
	if grandchild.Model != child.Model || grandchild.Thinking != child.Thinking || calls != 1 {
		t.Fatalf("inheritance %+v", grandchild)
	}
	restarted := &Engine{Store: e.Store, Config: e.Config}
	config, err := restarted.modelConfig(ctx, grandchild.ID)
	if err != nil || config.Provider != "alternate" || config.Model != "child" || config.Thinking != "high" {
		t.Fatalf("restart config %+v %v", config, err)
	}
	if e.Config.Model != "parent" || e.Config.Thinking != "medium" {
		t.Fatal("shared root defaults mutated")
	}
	for _, args := range []string{
		`{"name":"bad-model","prompt":"synthetic","model":"unknown"}`,
		`{"name":"bad-thinking","prompt":"synthetic","thinking":"unbounded"}`,
		`{"name":"bad-field","prompt":"synthetic","model_name":"alternate/child"}`,
	} {
		if _, err = e.taskCapability(ctx, parent, "agents.spawn", json.RawMessage(args)); err == nil {
			t.Fatalf("invalid spawn accepted %s", args)
		}
	}
	e.ValidateModel = func(_ context.Context, provider, model, thinking string) error {
		if model == "child" && thinking == "medium" {
			return errors.New("medium unsupported for child model")
		}
		return nil
	}
	if _, err = e.Tasks.SpawnWithOptions(ctx, parent, "inherited-thinking-invalid", "synthetic", tasks.AgentOptions{Model: "alternate/child"}); err == nil {
		t.Fatal("unsupported inherited thinking admitted")
	}
	children, err := e.Tasks.Collect(ctx, parent)
	if err != nil || len(children) != 1 {
		t.Fatalf("failed spawn admitted work %+v %v", children, err)
	}
}

func TestTaskCapabilityPythonNamesScopeAndBoundedText(t *testing.T) {
	e := taskEngine(t)
	ctx := context.Background()
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.taskCapability(ctx, parent, "agents.spawn", json.RawMessage(`{"name":"worker","prompt":"synthetic"}`))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	child := fields["id"].(string)
	if _, ok := fields["ID"]; ok {
		t.Fatal("CamelCase output")
	}
	args, _ := json.Marshal(map[string]any{"recipient_id": child, "dedup_key": "followup", "text": "synthetic message"})
	if _, err = e.taskCapability(ctx, parent, "agents.send", args); err != nil {
		t.Fatal(err)
	}
	if _, err = e.taskCapability(ctx, "unrelated", "agents.observe", json.RawMessage(`{"target":"`+child+`"}`)); err == nil {
		t.Fatal("unrelated observe accepted")
	}
	if _, err = e.taskCapability(ctx, child, "agents.progress", json.RawMessage(`{"text":"working"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err = e.taskCapability(ctx, parent, "agents.observe", json.RawMessage(`{"target":"`+child+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fields); err != nil || fields["progress"] != "working" {
		t.Fatalf("progress %s %v", raw, err)
	}
	if got, cut := boundedTaskText("αβγδε", 3); got != "αβγ" || !cut {
		t.Fatalf("unicode bound %q %v", got, cut)
	}
	for i := 0; i < 12; i++ {
		if err = e.Store.Append(ctx, child, store.Message{Role: "user", Text: strings.Repeat("ω", 500), ProviderData: json.RawMessage(`{"private":"omitted"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	preview, err := e.taskRecentMessages(ctx, parent, child, 3, 80)
	if err != nil || len(preview) != 3 {
		t.Fatalf("bounded history %+v %v", preview, err)
	}
	for _, m := range preview {
		if len([]rune(m.Text)) > 80 || !m.Truncated {
			t.Fatalf("unbounded message %+v", m)
		}
	}
	if preview[0].ID >= preview[2].ID {
		t.Fatal("preview not chronological")
	}
	for _, limit := range []int{-1, 51} {
		if _, err = e.taskRecentMessages(ctx, parent, child, limit, 80); err == nil {
			t.Fatal("invalid limit accepted")
		}
	}
	if _, err = e.taskRecentMessages(ctx, "unrelated", child, 3, 80); err == nil {
		t.Fatal("unrelated history exposed")
	}
}

func TestRemainingAgentCapabilitiesRenameBroadcastCollectDelete(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, parent, "first", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"child_id": child.ID, "name": "renamed"})
	if _, err = e.taskCapability(ctx, parent, "agents.rename", args); err != nil {
		t.Fatal(err)
	}
	if _, err = e.taskCapability(ctx, parent, "agents.broadcast", json.RawMessage(`{"text":"hello","dedup_key":"broadcast"}`)); err != nil {
		t.Fatal(err)
	}
	args, _ = json.Marshal(map[string]any{"targets": []string{"renamed"}, "timeout_ms": 0})
	raw, err := e.taskCapability(ctx, parent, "agents.collect", args)
	if err != nil {
		t.Fatal(err)
	}
	var agents []tasks.Agent
	if err = json.Unmarshal(raw, &agents); err != nil || len(agents) != 1 || agents[0].ID != child.ID {
		t.Fatalf("collect %s %v", raw, err)
	}
	// Missing cleanup support must fail visibly rather than claiming content purge.
	args, _ = json.Marshal(map[string]string{"child_id": child.ID})
	if _, err = e.taskCapability(ctx, parent, "agents.delete", args); err == nil {
		t.Fatal("delete claimed success without engine cleanup callback")
	}
}

func TestObservedAgentActivityCountsPersistedToolResultsWithoutHistoryBody(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, parent, "activity", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.AppendBatch(ctx, child.ID, []store.Message{{Role: "assistant", ToolCallID: "first", ToolName: "python_repl", Arguments: `{"code":"private body"}`}, {Role: "tool", ToolCallID: "first", ToolName: "python_repl", Text: "private result"}, {Role: "tool", ToolCallID: "second", ToolName: "python_repl", Text: "private other result"}}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"target": child.ID})
	raw, err := e.taskCapability(ctx, parent, "agents.observe", args)
	if err != nil {
		t.Fatal(err)
	}
	var observed tasks.Agent
	if err = json.Unmarshal(raw, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.ToolCount != 2 || observed.LastTool != "python_repl" || observed.Activity != "pending" || observed.ElapsedSeconds != 0 {
		t.Fatalf("activity %+v", observed)
	}
	if strings.Contains(string(raw), "private") {
		t.Fatal("activity snapshot leaked history body")
	}
}

// A refused or failed spawn leaves no conversation.
func TestRefusedSpawnLeavesNothingInTheStore(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e.Store = db
	root, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func(why string, spawn func() error) {
		t.Helper()
		before, err := e.Store.ListConversations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = spawn(); err == nil {
			t.Fatalf("%s: admitted", why)
		}
		after, err := e.Store.ListConversations(ctx)
		if err != nil || !slices.Equal(before, after) {
			t.Fatalf("%s: conversations %v -> %v %v", why, before, after, err)
		}
	}
	parent := root
	for _, name := range []string{"a", "b", "c", "d"} { // the default depth
		child, err := e.Tasks.Spawn(ctx, parent, name, "synthetic")
		if err != nil {
			t.Fatal(err)
		}
		parent = child.ID
	}
	unchanged("depth", func() error { _, err := e.Tasks.Spawn(ctx, parent, "deep", "no"); return err })

	child, err := e.Tasks.Spawn(ctx, root, "parent", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	validate := e.ValidateModel
	e.ValidateModel = func(context.Context, string, string, string) error {
		return e.Tasks.Cancel(ctx, root, child.ID) // after the first check of the limits
	}
	unchanged("parent cancelled meanwhile", func() error { _, err := e.Tasks.Spawn(ctx, child.ID, "late", "no"); return err })
	e.ValidateModel = validate

	refuseState(t, path, "model/%")
	unchanged("settings not written", func() error { _, err := e.Tasks.Spawn(ctx, root, "unset", "no"); return err })
}

// A provisional conversation someone wrote to is not discarded.
func TestDiscardKeepsAUsedConversation(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.Append(ctx, id, store.Message{Role: "user", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err = e.DiscardAgentConversation(ctx, id); !errors.Is(err, store.ErrInvalidState) {
		t.Fatalf("discard %v", err)
	}
	if rows, err := e.Store.Messages(ctx, id); err != nil || len(rows) != 1 {
		t.Fatalf("messages %+v %v", rows, err)
	}
}

// refuseState makes every write of a new state key matching like fail.
func refuseState(t *testing.T, path, like string) (allow func()) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON state WHEN NEW.key LIKE '` + like + `' BEGIN SELECT RAISE(ABORT,'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.Exec(`DROP TRIGGER refuse`); err != nil {
			t.Fatal(err)
		}
	}
}
