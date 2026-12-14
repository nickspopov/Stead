package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func sourceRows(t *testing.T, e *Engine, id string) []store.MessageView {
	t.Helper()
	rows, _, err := e.Store.MessagesAfter(context.Background(), id, 0, 100, 4096)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// checkRows compares each row's source and requires one shared run ID.
func checkRows(t *testing.T, rows []store.MessageView, want ...store.Source) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("rows %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, row := range rows {
		if row.Source == nil || *row.Source != want[i] {
			t.Errorf("row %d %s %q: source %+v, want %+v", i, row.Role, row.Text.Text, row.Source, want[i])
		}
		if row.RunID == "" || row.RunID != rows[0].RunID {
			t.Errorf("row %d run %q, want %q", i, row.RunID, rows[0].RunID)
		}
	}
}

func textProvider(text string) sessionTestProvider {
	return func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: text}, nil
	}
}

func TestDirectOwnerInputSources(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	slack, _ := e.StartConversation(ctx)
	if _, err := e.RespondInput(ctx, slack, "slack:L1:1", "hi"); err != nil {
		t.Fatal(err)
	}
	checkRows(t, sourceRows(t, e, slack), store.Source{Kind: "owner", Via: "slack", Relation: "owner"}, assistantSource)
	cli, _ := e.StartConversation(ctx)
	if _, err := e.Respond(ctx, cli, "hi"); err != nil {
		t.Fatal(err)
	}
	checkRows(t, sourceRows(t, e, cli), store.Source{Kind: "owner"}, assistantSource)
}

func TestTaskAndSteeredRowsCarryAdmissionSource(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	id, _ := e.StartConversation(ctx)
	bash := store.Source{Kind: "host", Event: "bash-done"}
	job := store.Source{Kind: "job", ID: "j1", Name: "pulse", JobKind: "heartbeat"}
	primary, err := e.Tasks.Enqueue(ctx, id, "proc-1", "[bash-done]\n{}", bash)
	if err != nil {
		t.Fatal(err)
	}
	steer, err := e.Tasks.EnqueueWithMode(ctx, id, "beat-1", "[heartbeat pulse]\n\ncheck", "steer", job)
	if err != nil {
		t.Fatal(err)
	}
	bash.WorkID, job.WorkID = primary.ID, steer.ID
	if _, started, err := e.TryRespondInput(ctx, id, "task:"+primary.ID, "[bash-done]\n{}"); err != nil || !started {
		t.Fatal(started, err)
	}
	checkRows(t, sourceRows(t, e, id), bash, job, assistantSource)
}

func TestSteeredSlackInputIsOwnerInsideTheRun(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	id, _ := e.StartConversation(ctx)
	sent := false
	_, err := e.RespondSteered(ctx, id, "slack:L1:1", "first", nil, func(context.Context, bool) ([]input.SteeringInput, error) {
		if sent {
			return nil, nil
		}
		sent = true
		return []input.SteeringInput{{InputKey: "slack:L1:2", Text: "second"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := store.Source{Kind: "owner", Via: "slack", Relation: "owner"}
	checkRows(t, sourceRows(t, e, id), owner, owner, assistantSource)
}

func TestRepairRowsAreInterruptedToolRowsOutsideRuns(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	id, _ := e.StartConversation(ctx)
	if err := e.Store.Append(ctx, id, store.Message{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":""}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "again"); err != nil {
		t.Fatal(err)
	}
	rows := sourceRows(t, e, id)
	if len(rows) != 4 {
		t.Fatalf("rows %+v", rows)
	}
	if repair := rows[1]; repair.Role != "tool" || repair.Source == nil || *repair.Source != (store.Source{Kind: "tool", Event: "interrupted"}) || repair.RunID != "" {
		t.Fatalf("repair row %+v source %+v", repair, repair.Source)
	}
	checkRows(t, rows[2:], store.Source{Kind: "owner"}, assistantSource)
}

func TestBashDoneAdmissionIsHostEvent(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	id, _ := e.StartConversation(ctx)
	if err := e.NotifyProcess(ctx, processes.Event{ID: "proc-1", OwnerID: id, Handle: processes.Handle{ID: "h1", OwnerID: id, Status: "completed"}, OriginRequestID: "req-1"}); err != nil {
		t.Fatal(err)
	}
	a, ok, err := e.Tasks.AdmissionByKey(ctx, id, "proc-1")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got, err := e.Tasks.InputSource(ctx, "task:"+a.ID); err != nil || got != (store.Source{Kind: "host", Event: "bash-done", ID: "h1", WorkID: a.ID, OriginRequestID: "req-1"}) {
		t.Fatalf("bash-done source %+v %v", got, err)
	}
}

func TestSessionFirstPromptRecordsCreator(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	creator, _ := e.StartConversation(ctx)
	raw := sessionCall(t, e, creator, "sessions.create", map[string]any{"name": "helper", "prompt": "start"})
	var created struct {
		Admission struct{ ID string } `json:"admission"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.Admission.ID == "" {
		t.Fatalf("create %s %v", raw, err)
	}
	want := store.Source{Kind: "agent", ID: creator, Name: "root", Relation: "peer", WorkID: created.Admission.ID}
	if got, err := e.Tasks.InputSource(ctx, "task:"+created.Admission.ID); err != nil || got != want {
		t.Fatalf("session prompt source %+v %v", got, err)
	}
}

func TestAgentMessageSourcesMatchTheirLabels(t *testing.T) {
	ctx := context.Background()
	e, work, parent := roleEngine(t)
	alpha, err := spawnWithRole(t, e, parent, `{"name":"alpha","prompt":"brief"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.taskCapability(ctx, alpha.ID, "agents.send", json.RawMessage(`{"recipient_id":"`+parent+`","dedup_key":"up","text":"done"}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		where, arg string
		want       store.Source
	}{
		{`conversation_id=? AND dedup_key IS NULL`, alpha.ID, store.Source{Kind: "agent", ID: parent, Name: "root", Relation: "parent"}},
		{`conversation_id=? AND dedup_key='up'`, parent, store.Source{Kind: "agent", ID: alpha.ID, Name: "alpha", Relation: "child"}},
	} {
		var id string
		if err = work.QueryRow(`SELECT id FROM work WHERE `+c.where, c.arg).Scan(&id); err != nil {
			t.Fatal(err)
		}
		c.want.WorkID = id
		if got, err := e.Tasks.InputSource(ctx, "task:"+id); err != nil || got != c.want {
			t.Errorf("%s: source %+v %v, want %+v", c.where, got, err, c.want)
		}
	}
}

func TestGoalContinuationCueIsHostRowInsideTheRun(t *testing.T) {
	ctx := context.Background()
	e, id, _ := harnessTestEngine(t, harnessTestProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return goalText("Okay."), nil
	}))
	requestedGoal(t, e, id, 0)
	if _, err := e.Respond(ctx, id, "Work on the goal"); err != nil {
		t.Fatal(err)
	}
	want := []store.Source{{Kind: "owner"}}
	for i := 0; i < goalTextContinuationLimit; i++ {
		want = append(want, assistantSource, store.Source{Kind: "host", Event: "goal-continuation"})
	}
	checkRows(t, sourceRows(t, e, id), append(want, assistantSource)...)
}

func TestToolRowsCarrySourceAndRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: &scripted{t: t}, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	t.Cleanup(func() { e.Close(); db.Close() })
	id, _ := e.StartConversation(context.Background())
	if _, err = e.Respond(context.Background(), id, "compute"); err != nil {
		t.Fatal(err)
	}
	rows := sourceRows(t, e, id)
	checkRows(t, rows, store.Source{Kind: "owner"}, assistantSource, assistantSource, toolSource, assistantSource)
	if !strings.Contains(rows[3].Stdout.Text, "42") {
		t.Fatalf("tool row %+v", rows[3])
	}
}
