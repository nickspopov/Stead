package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/service"
)

// A child that ends its turn while its command runs is waiting: its parent
// hears nothing until the command ends and the woken child finishes, then
// exactly one [subagent-done] completion. A host restart cancels the command
// without a [bash-done]; the child is woken all the same.
func TestChildWaitsForItsCommandAcrossRestart(t *testing.T) {
	home, c := daemonHome(t, false)
	start := func() chan error {
		errc := make(chan error, 1)
		go func() { errc <- runtimeCommand("daemon", home, c, "", "") }()
		waitRunning(t, home, errc)
		return errc
	}
	errc := start()
	api := newAPIClient(t, home)
	ctx := context.Background()
	code, created, err := api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": "create-1", "type": "conversation.create", "payload": map[string]any{"name": "waiting test", "cwd": home}})
	if err != nil || code != http.StatusOK {
		t.Fatalf("create %d %v %v", code, created, err)
	}
	conversation, _ := created["conversation_id"].(string)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "tasks.sqlite")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	waiting := func(name string) bool {
		var deferred string
		err := db.QueryRow(`SELECT deferred_work FROM agents WHERE name=? AND status='completed'`, name).Scan(&deferred)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return deferred != ""
	}
	notices := func(name string) []string {
		rows, err := db.Query(`SELECT w.prompt FROM work w JOIN agents a ON a.id=w.sender_id WHERE w.conversation_id=? AND w.dedup_key LIKE 'completion:%' AND a.name=? ORDER BY w.created_ns`, conversation, name)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var prompt string
			if err = rows.Scan(&prompt); err != nil {
				t.Fatal(err)
			}
			out = append(out, prompt)
		}
		return out
	}
	idle := func() bool {
		var active int
		if err := db.QueryRow(`SELECT COUNT(*) FROM work WHERE status IN ('pending','running')`).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return active == 0
	}
	spawn := func(request, name, command string) {
		text := "py:import stead\nstead.call('agents.spawn', name='" + name + "', prompt=\"py:bash('" + command + "')\")"
		if _, _, err := api.do(ctx, http.MethodPost, "/v1/profiles/default/commands", map[string]any{"request_id": request, "type": "input.submit", "conversation_id": conversation, "payload": map[string]any{"text": text, "mode": "follow_up"}}); err != nil {
			t.Fatal(err)
		}
	}

	spawn("input-1", "builder", "sleep 3")
	waitFor("builder never waited", func() bool { return waiting("builder") })
	if got := notices("builder"); len(got) != 0 {
		t.Fatalf("parent notified while the command runs: %q", got)
	}
	waitFor("builder never completed", func() bool { return len(notices("builder")) > 0 && idle() })
	if got := notices("builder"); len(got) != 1 || !strings.HasPrefix(got[0], "[subagent-done builder]") || !strings.Contains(got[0], ") completed.\nResult:\necho [bash-done]") || !strings.Contains(got[0], `"command":"sleep 3"`) || !strings.Contains(got[0], `"exit_code":0`) {
		t.Fatalf("notices %q", got)
	}

	spawn("input-2", "sleeper", "sleep 300")
	waitFor("sleeper never waited", func() bool { return waiting("sleeper") })
	if _, err = service.Request(ctx, home, "restart"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-errc:
		if err == nil || !strings.Contains(err.Error(), "restart requested") {
			t.Fatalf("restart: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if !waiting("sleeper") || len(notices("sleeper")) != 0 {
		t.Fatal("waiting did not survive the restart")
	}
	errc = start()
	waitFor("sleeper never completed", func() bool { return len(notices("sleeper")) > 0 && idle() })
	// The shutdown cancelled the command, which emits no [bash-done].
	if got := notices("sleeper"); len(got) != 1 || !strings.HasPrefix(got[0], "[subagent-done sleeper]") || !strings.Contains(got[0], ") completed.\nResult:\necho [host wait-ended]") {
		t.Fatalf("notices %q", got)
	}
	if _, err = service.Request(ctx, home, "stop"); err != nil {
		t.Fatal(err)
	}
	if err = <-errc; err != nil {
		t.Fatal(err)
	}
}
