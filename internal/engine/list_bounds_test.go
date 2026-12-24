package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/tasks"
)

var longReport = strings.Repeat("é", 2000)

// longFamily has a root with 150 settled children, whose names sort against
// their age, and 2 running ones. The extra SQL statements run last.
func longFamily(t *testing.T, extra ...string) *Engine {
	t.Helper()
	e := taskEngine(t)
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	service, err := tasks.Open(tasks.Config{Path: path, Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	e.Tasks = service
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insert := func(id, name, status string, finished int) {
		if _, err := db.Exec(`INSERT INTO agents(id,parent_id,name,status,result) VALUES(?,'root',?,?,?)`, id, name, status, longReport); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,finished_ns) VALUES(?,?,'',?,1,1,?)`, "work-"+id, id, status, finished); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 150; i++ {
		insert(fmt.Sprintf("done-%d", i), fmt.Sprintf("n%03d", 200-i), "completed", i)
	}
	insert("run-1", "a", "running", 0)
	insert("run-2", "z", "running", 0)
	for _, statement := range extra {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func agentCall(t *testing.T, e *Engine, conversation, method, args string) map[string]tasks.Agent {
	t.Helper()
	raw, err := e.taskCapability(context.Background(), conversation, method, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > kernel.MaxHostBytes {
		t.Fatalf("%s returns %d bytes", method, len(raw))
	}
	var agents []tasks.Agent
	if err = json.Unmarshal(raw, &agents); err != nil {
		t.Fatal(err)
	}
	byID := map[string]tasks.Agent{}
	for _, a := range agents {
		byID[a.ID] = a
	}
	return byID
}

func TestAgentListsKeepLiveAndNewestSettled(t *testing.T) {
	e := longFamily(t)
	for _, c := range []struct {
		conversation, method, whole string
		others                      []string
	}{
		{"root", "agents.list", `stead.agents.collect(targets=["done-150"])`, []string{"run-1", "run-2"}},
		{"root", "agents.family", `stead.agents.collect(targets=["done-150"])`, []string{"run-1", "run-2"}},
		{"run-1", "agents.family", `stead.agents.observe(target="done-150")`, []string{"root", "run-2"}},
	} {
		t.Run(c.conversation+" "+c.method, func(t *testing.T) {
			got := agentCall(t, e, c.conversation, c.method, `{}`)
			if len(got) != 100+len(c.others) {
				t.Fatalf("%d agents", len(got))
			}
			want := c.others
			for i := 51; i <= 150; i++ {
				want = append(want, fmt.Sprintf("done-%d", i))
			}
			for _, id := range want {
				if _, ok := got[id]; !ok {
					t.Fatalf("%s is missing", id)
				}
			}
			result := got["done-150"].Result
			if !strings.HasPrefix(result, strings.Repeat("é", 300)+" ") || !strings.Contains(result, c.whole) || len(result) > 800 {
				t.Fatalf("preview %q", result)
			}
		})
	}
	// A parent that is itself settled stays in the family.
	child, err := e.Tasks.Spawn(context.Background(), "done-1", "nested", "brief")
	if err != nil {
		t.Fatal(err)
	}
	if got := agentCall(t, e, child.ID, "agents.family", `{}`); got["done-1"].ID == "" {
		t.Fatalf("family without the parent: %v", got)
	}
}

func TestAgentListsKeepSettledChildrenWithOpenWork(t *testing.T) {
	e := longFamily(t,
		`INSERT INTO work(id,conversation_id,job_id,prompt,status,scheduled_ns,created_ns) VALUES('due','done-1','job','','pending',2,2)`,
		`UPDATE work SET notify_parent=1,notified=0 WHERE conversation_id='done-2'`)
	for _, c := range [][2]string{{"root", "agents.list"}, {"root", "agents.family"}, {"run-1", "agents.family"}} {
		got := agentCall(t, e, c[0], c[1], `{}`)
		if got["done-1"].Status != "pending" || got["done-2"].Status != "completed" {
			t.Errorf("%s of %s: queued %q, notice due %q", c[1], c[0], got["done-1"].Status, got["done-2"].Status)
		}
	}
}

func TestCollectReturnsWholeResultsOrAsksForTargets(t *testing.T) {
	e := longFamily(t)
	got := agentCall(t, e, "root", "agents.collect", `{"targets":["done-1","n050"]}`)
	if len(got) != 2 || got["done-1"].Result != longReport || got["done-150"].Result != longReport {
		t.Fatalf("collect %v", got)
	}
	_, err := e.taskCapability(context.Background(), "root", "agents.collect", json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "targets") {
		t.Fatalf("collect of all: %v", err)
	}
	// One result too large alone gets the kernel's error: fewer targets cannot help.
	e = longFamily(t, `UPDATE agents SET result=printf('%.*c',300000,'x') WHERE id='done-1'`)
	if _, err = e.taskCapability(context.Background(), "root", "agents.collect", json.RawMessage(`{"targets":["done-1"]}`)); err != nil {
		t.Fatalf("collect of one: %v", err)
	}
}

func TestShellListKeepsRunningAndNewestEnded(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	root := t.TempDir()
	shells, err := processes.Open(processes.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer shells.Close()
	e.Processes = shells
	command := "sleep 30 # " + longReport
	running, err := shells.Start(ctx, "owner", command, processes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "processes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The last to end started first.
	for i := 1; i <= 150; i++ {
		if _, err = db.Exec(`INSERT INTO executions(id,owner,command,cwd,env,persistent,status,exit_code,created_ns,finished_ns,memory_limit,disk_limit,notified) VALUES(?,'owner',?,'/','{}',0,'exited',0,?,?,1,1,1)`, fmt.Sprintf("done-%d", i), command, 200-i, 1000+i); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := e.processCapability(ctx, "owner", "shell.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > kernel.MaxHostBytes {
		t.Fatalf("shell.list returns %d bytes", len(raw))
	}
	var handles []processes.Handle
	if err = json.Unmarshal(raw, &handles); err != nil {
		t.Fatal(err)
	}
	has := func(id string) bool {
		return slices.ContainsFunc(handles, func(h processes.Handle) bool { return h.ID == id })
	}
	if len(handles) != 101 || !has(running.ID) || !has("done-51") || !has("done-150") {
		t.Fatalf("%d shells", len(handles))
	}
	for _, h := range handles {
		if len(h.Command) > 800 || !strings.Contains(h.Command, `stead.call("shell.poll", id="`+h.ID+`")`) {
			t.Fatalf("preview %q", h.Command)
		}
	}
	raw, err = e.processCapability(ctx, "owner", "shell.poll", json.RawMessage(`{"id":"done-1"}`))
	var whole processes.Handle
	if err != nil || json.Unmarshal(raw, &whole) != nil || whole.Command != command {
		t.Fatalf("poll %v", err)
	}
}
