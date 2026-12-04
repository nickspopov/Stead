package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/tasks"
)

// A child whose turn ended while its command ran is listed as waiting on it.
// A kill emits no [bash-done]; the child is woken anyway, and its parent gets
// one completion.
func TestWaitingChildListsCommandAndIsWokenAfterKill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	shells, err := processes.Open(processes.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer shells.Close()
	e.Processes = shells
	parent, _ := e.StartConversation(ctx)
	child, err := e.Tasks.Spawn(ctx, parent, "worker", "[task from parent]\n\nbrief")
	if err != nil {
		t.Fatal(err)
	}
	h, err := shells.Start(ctx, child.ID, "sleep 30 # ci", processes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Tasks.Start(ctx); err != nil {
		t.Fatal(err)
	}
	list := func() tasks.Agent {
		raw, err := e.taskCapability(ctx, parent, "agents.list", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var agents []tasks.Agent
		if err = json.Unmarshal(raw, &agents); err != nil || len(agents) != 1 {
			t.Fatalf("agents %s %v", raw, err)
		}
		return agents[0]
	}
	notices := func() []string {
		history, err := e.Store.Messages(ctx, parent)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range history {
			if m.Role == "user" && strings.HasPrefix(m.Text, "[subagent-") {
				out = append(out, m.Text)
			}
		}
		return out
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			if ctx.Err() != nil {
				t.Fatal(what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("child never waited", func() bool { return list().Status == "waiting" })
	agent := list()
	if len(agent.WaitingOn) != 1 || !strings.HasPrefix(agent.WaitingOn[0], `command "sleep 30 # ci" running `) {
		t.Fatalf("waiting on %q", agent.WaitingOn)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("parent notified while the command runs: %q", got)
	}
	if _, err = shells.Kill(ctx, child.ID, h.ID, 0); err != nil {
		t.Fatal(err)
	}
	waitFor("parent never notified", func() bool { return len(notices()) > 0 })
	waitFor("child never completed", func() bool { return list().Status == "completed" })
	got := notices()
	if len(got) != 1 || !strings.HasPrefix(got[0], "[subagent-done worker]") || !strings.Contains(got[0], ") completed.") {
		t.Fatalf("notices %q", got)
	}
	history, err := e.Store.Messages(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last := history[len(history)-2]; last.Role != "user" || !strings.HasPrefix(last.Text, "[host wait-ended]\n"+routeParent) {
		t.Fatalf("wake %+v", last)
	}
}
