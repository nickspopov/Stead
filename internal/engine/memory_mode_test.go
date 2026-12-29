package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type systemRecorder struct{ system map[string]string }

func (p *systemRecorder) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	p.system[r.Conversation] = r.System
	return provider.Result{Text: "done"}, nil
}

func memoryModeEngine(t *testing.T) (*Engine, *sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	e, work, parent := roleEngine(t)
	m, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err = m.Write(ctx, "facts.md", "# Facts\n\nROOT-MARKER\n", "synthetic root"); err != nil {
		t.Fatal(err)
	}
	if err = m.Write(ctx, "deferred/topic/a.md", "# Deferred\n\nDEFERRED-MARKER\n", "synthetic deferred"); err != nil {
		t.Fatal(err)
	}
	e.Memory = m
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	return e, work, parent
}

func TestSpawnMemoryNoneHidesMemoryFromPromptAndCapabilities(t *testing.T) {
	ctx := context.Background()
	e, work, parent := memoryModeEngine(t)
	full, err := spawnWithRole(t, e, parent, `{"name":"thinker","prompt":"why"}`)
	if err != nil {
		t.Fatal(err)
	}
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"BRIEF-MARKER","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	if full.Memory != "full" || none.Memory != "none" {
		t.Fatalf("spawn receipts %+v %+v", full, none)
	}
	raw, err := e.taskCapability(ctx, parent, "agents.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var listed []tasks.Agent
	if err = json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	modes := map[string]string{}
	for _, a := range listed {
		modes[a.Name] = a.Memory
	}
	if modes["thinker"] != "full" || modes["coder"] != "none" {
		t.Fatalf("agents.list memory %v", modes)
	}

	recorder := &systemRecorder{system: map[string]string{}}
	e.Provider = recorder
	for _, id := range []string{full.ID, none.ID} {
		if _, err = e.Respond(ctx, id, "go"); err != nil {
			t.Fatal(err)
		}
	}
	fullSystem, noneSystem := recorder.system[full.ID], recorder.system[none.ID]
	if !strings.Contains(fullSystem, "ROOT-MARKER") || !strings.Contains(fullSystem, "## Deferred memory") {
		t.Fatalf("full child lost the memory snapshot:\n%s", fullSystem)
	}
	for _, leaked := range []string{"ROOT-MARKER", "Committed agent memory", "## Deferred memory", "deferred/topic"} {
		if strings.Contains(noneSystem, leaked) {
			t.Fatalf("none child prompt contains %q:\n%s", leaked, noneSystem)
		}
	}
	if !strings.Contains(noneSystem, noMemoryNotice) {
		t.Fatalf("none child prompt lacks the notice:\n%s", noneSystem)
	}
	var brief string
	if err = work.QueryRow(`SELECT prompt FROM work WHERE conversation_id=?`, none.ID).Scan(&brief); err != nil || !strings.Contains(brief, "BRIEF-MARKER") {
		t.Fatalf("none child brief %q %v", brief, err)
	}

	calls := map[string]string{
		"memory.read":   `{"path":"facts.md"}`,
		"memory.list":   `{}`,
		"memory.stats":  `{}`,
		"memory.search": `{"query":"ROOT"}`,
		"memory.write":  `{"path":"x.md","content":"# X\n"}`,
		"memory.edit":   `{"path":"facts.md","old_str":"a","new_str":"b"}`,
		"memory.append": `{"path":"facts.md","text":"x"}`,
		"memory.delete": `{"path":"facts.md"}`,
		"memory.log":    `{}`,
		"recall.search": `{"query":"go"}`,
	}
	for _, conversation := range []string{parent, none.ID} {
		if err = e.Store.Append(ctx, conversation, store.Message{Role: "user", Text: "go marker in " + conversation}); err != nil {
			t.Fatal(err)
		}
	}
	messageIn := func(conversation string) int64 {
		history, err := e.Store.Messages(ctx, conversation)
		if err != nil || len(history) == 0 {
			t.Fatalf("history of %s: %v", conversation, err)
		}
		return history[len(history)-1].ID
	}
	calls["recall.read"] = fmt.Sprintf(`{"message_id":%d}`, messageIn(parent))
	calls["recall.image"] = fmt.Sprintf(`{"message_id":%d}`, messageIn(parent))
	calls["recall.summaries"] = fmt.Sprintf(`{"conversation":%q}`, parent)
	for method, args := range calls {
		if _, err = e.capability(ctx, none.ID, method, json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), "memory none") {
			t.Errorf("%s from none child: %v", method, err)
		}
	}
	// A memory none child reads its own conversation.
	for method, args := range map[string]string{
		"recall.search":    `{"query":"go marker","scope":"here"}`,
		"recall.read":      fmt.Sprintf(`{"message_id":%d}`, messageIn(none.ID)),
		"recall.summaries": `{}`,
	} {
		if _, err = e.capability(ctx, none.ID, method, json.RawMessage(args)); err != nil {
			t.Errorf("%s of its own conversation from none child: %v", method, err)
		}
	}
	for _, method := range []string{"memory.read", "memory.stats", "memory.search", "recall.search", "recall.read", "recall.summaries", "memory.log"} {
		if _, err = e.capability(ctx, full.ID, method, json.RawMessage(calls[method])); err != nil {
			t.Errorf("%s from full child: %v", method, err)
		}
	}
	if _, err = e.capability(ctx, parent, "memory.read", json.RawMessage(calls["memory.read"])); err != nil {
		t.Errorf("root memory.read: %v", err)
	}

	stats, err := e.MemoryStats(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var reads int64
	for _, note := range stats.Entries {
		reads += note.Reads
	}
	if reads != 2 {
		t.Fatalf("want one full child and one parent read, got %d", reads)
	}

	if err = e.SetConversationModel(ctx, none.ID, "", "other/model", ""); err != nil {
		t.Fatal(err)
	}
	if isNone, err := e.memoryNone(ctx, none.ID); err != nil || !isNone {
		t.Fatalf("model switch dropped memory mode: %v %v", isNone, err)
	}
}

func TestSpawnMemoryRoleDefaultOverrideAndValidation(t *testing.T) {
	e, _, parent := roleEngine(t)
	harnessCall(t, e, parent, "harness.create", map[string]any{"entry": harness.Entry{ID: "worker", Kind: harness.Subagent, Title: "Worker", Content: "Code to spec.", Memory: "none"}})
	child, err := spawnWithRole(t, e, parent, `{"name":"w1","prompt":"build","role":"worker"}`)
	if err != nil || child.Memory != "none" {
		t.Fatalf("role default %+v %v", child, err)
	}
	child, err = spawnWithRole(t, e, parent, `{"name":"w2","prompt":"build","role":"worker","memory":"full"}`)
	if err != nil || child.Memory != "full" {
		t.Fatalf("spawn override %+v %v", child, err)
	}
	if _, err = spawnWithRole(t, e, parent, `{"name":"w3","prompt":"build","memory":"partial"}`); err == nil || !strings.Contains(err.Error(), "memory must be full or none") {
		t.Fatalf("invalid memory admitted: %v", err)
	}
	if agents, err := e.Tasks.Collect(context.Background(), parent); err != nil || len(agents) != 2 {
		t.Fatalf("rejected spawn left an agent: %+v %v", agents, err)
	}
	for _, entry := range []harness.Entry{
		{ID: "bad", Kind: harness.Subagent, Title: "Bad", Content: "x", Memory: "partial"},
		{ID: "prompt", Kind: harness.Prompt, Title: "Prompt", Content: "x", Memory: "none"},
	} {
		raw, _ := json.Marshal(map[string]any{"entry": entry})
		if _, err := e.harnessCapability(context.Background(), parent, "harness.create", raw); err == nil {
			t.Errorf("harness entry %s with memory %q accepted", entry.ID, entry.Memory)
		}
	}
}

func TestMemoryNoneChildPromptOmitsMemorySection(t *testing.T) {
	ctx := context.Background()
	e, _, parent := memoryModeEngine(t)
	section := "# Memory\n- MEMORY-RULE-MARKER"
	e.Config.System = "BASE\n\n" + section + "\n\n# Tail\n- TAIL-MARKER"
	e.Config.ChildSystem = "CHILD\n\n" + section + "\n\n# Tail\n- TAIL-MARKER"
	e.Config.MemoryPrompt = section
	full, err := spawnWithRole(t, e, parent, `{"name":"thinker","prompt":"why"}`)
	if err != nil {
		t.Fatal(err)
	}
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"spec","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &systemRecorder{system: map[string]string{}}
	e.Provider = recorder
	for _, id := range []string{parent, full.ID, none.ID} {
		if _, err = e.Respond(ctx, id, "go"); err != nil {
			t.Fatal(err)
		}
	}
	for id, base := range map[string]string{parent: "BASE", full.ID: "CHILD"} {
		if !strings.HasPrefix(recorder.system[id], base+"\n\n"+section+"\n\n# Tail") {
			t.Fatalf("root or child prompt with memory section missing for %s:\n%s", id, recorder.system[id])
		}
	}
	noneSystem := recorder.system[none.ID]
	if strings.Contains(noneSystem, "# Memory\n") || strings.Contains(noneSystem, "MEMORY-RULE-MARKER") || !strings.HasPrefix(noneSystem, "CHILD\n\n# Tail\n- TAIL-MARKER") {
		t.Fatalf("none child prompt kept the memory section:\n%s", noneSystem)
	}
}

func TestMemoryNoneChildCannotGrantFullMemory(t *testing.T) {
	e, _, parent := memoryModeEngine(t)
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"spec","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := spawnWithRole(t, e, none.ID, `{"name":"helper","prompt":"part"}`)
	if err != nil || grandchild.Memory != "none" {
		t.Fatalf("omitted memory under a none parent: %+v %v", grandchild, err)
	}
	if _, err = spawnWithRole(t, e, none.ID, `{"name":"escalate","prompt":"part","memory":"full"}`); err == nil || !strings.Contains(err.Error(), "cannot spawn a memory full child") {
		t.Fatalf("none child spawned a full child: %v", err)
	}
	if agents, err := e.Tasks.Collect(context.Background(), none.ID); err != nil || len(agents) != 1 {
		t.Fatalf("rejected spawn left an agent: %+v %v", agents, err)
	}
}
