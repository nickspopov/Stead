package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

func goalOperatorHome(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	// Deliberately nonexistent provider executables prove administration does not
	// load a provider, require credentials, or start a Python worker.
	data := []byte(`{"provider":"unavailable","model":"unavailable","node":"/missing/node","python":"/missing/python"}`)
	if err := os.WriteFile(filepath.Join(home, "config.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := h.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.GoalCreate(context.Background(), "explicit owner requested task", 100, true); err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Harness: h}
	target, err := runtime.GoalUsageTarget(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.AccountGoalUsage(context.Background(), id, target, nil); err != nil {
		t.Fatal(err)
	}
	return home, id
}
func goalOperatorCall(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	err := goalsCommandIO(context.Background(), args, &out, &diagnostic)
	return out.String(), diagnostic.String(), err
}
func TestGoalsOperatorGetPauseResumeClearWithoutProvider(t *testing.T) {
	home, id := goalOperatorHome(t)
	for _, action := range []string{"get", "pause", "get"} {
		out, _, err := goalOperatorCall(t, action, "--home", home, "--conversation", id)
		if err != nil {
			t.Fatalf("%s %v", action, err)
		}
		if !strings.Contains(out, `"status":"active"`) || !strings.Contains(out, "total usage unknown") {
			t.Fatalf("unknown budget hidden: %s", out)
		}
		if action == "pause" && !strings.Contains(out, "paused by owner") {
			t.Fatal(out)
		}
	}
	if out, _, err := goalOperatorCall(t, "resume", "--home", home, "--conversation", id); !errors.Is(err, engine.ErrGoalBudget) || out != "" {
		t.Fatalf("unknown budget resume did not fail upfront: %s %v", out, err)
	}
	if out, _, err := goalOperatorCall(t, "get", "--home", home, "--conversation", id); err != nil || !strings.Contains(out, "paused by owner") {
		t.Fatalf("failed resume unpaused goal: %s %v", out, err)
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Harness: h}
	if err = runtime.ResumeGoal(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.GoalUsageTarget(context.Background(), id); !errors.Is(err, engine.ErrGoalBudget) {
		t.Fatal("operator resume bypassed unknown budget", err)
	}
	db.Close()
	out, _, err := goalOperatorCall(t, "clear", "--home", home, "--conversation", id)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Goal *harness.Goal `json:"goal"`
	}
	if err = json.Unmarshal([]byte(out), &response); err != nil || response.Goal == nil || response.Goal.Status != "cancelled" || response.Goal.CancelledAt == nil || response.Goal.CompletedAt != nil || response.Goal.Turns != 1 {
		t.Fatalf("false achievement/writeoff %s %v", out, err)
	}
	// Process-level reopen shows the operator escape is authoritative and durable.
	db, err = store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err = harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime = &engine.Engine{Store: db, Harness: h}
	if target, err := runtime.GoalUsageTarget(context.Background(), id); err != nil || target != "" {
		t.Fatal("cancelled goal still blocks normal inference", target, err)
	}
	if yes, _, err := runtime.GoalContinuation(context.Background(), id); err != nil || yes {
		t.Fatal("clear revived goal", yes, err)
	}
}
func TestGoalsOperatorLiveOwnerLockIsNotBypassed(t *testing.T) {
	home, id := goalOperatorHome(t)
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	for _, action := range []string{"get", "pause", "resume", "clear"} {
		out, _, err := goalOperatorCall(t, action, "--home", home, "--conversation", id)
		if err == nil || !strings.Contains(err.Error(), "stop its runtime first") || out != "" {
			t.Fatalf("lock bypass %s %s %v", action, out, err)
		}
	}
}
func TestGoalsOperatorArgumentsAndMissingState(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"clear"}, {"get", "--home", "x"}, {"get", "--conversation", "x"}, {"get", "--home", "x", "--conversation", "y", "extra"}} {
		if _, _, err := goalOperatorCall(t, args...); err == nil {
			t.Fatalf("invalid accepted %v", args)
		}
	}
	for _, args := range [][]string{{"--help"}, {"get", "--help"}} {
		if _, help, err := goalOperatorCall(t, args...); err != nil || !strings.Contains(help, "Provider-free") {
			t.Fatal(help, err)
		}
	}
	home, id := goalOperatorHome(t)
	if _, _, err := goalOperatorCall(t, "clear", "--home", home, "--conversation", "unknown"); err == nil {
		t.Fatal("unknown conversation accepted")
	}
	if err := os.Remove(filepath.Join(home, "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := goalOperatorCall(t, "get", "--home", home, "--conversation", id); err == nil {
		t.Fatal("missing DB auto-created")
	}
	if _, err := os.Stat(filepath.Join(home, "state.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("new DB created", err)
	}
}
func TestGoalsOperatorRefusesSymlinkDatabaseAndMalformedConfiguration(t *testing.T) {
	home, id := goalOperatorHome(t)
	state := filepath.Join(home, "state.sqlite")
	moved := filepath.Join(t.TempDir(), "state.sqlite")
	if err := os.Rename(state, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, state); err != nil {
		t.Fatal(err)
	}
	if _, _, err := goalOperatorCall(t, "clear", "--home", home, "--conversation", id); err == nil {
		t.Fatal("symlink DB accepted")
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := goalOperatorCall(t, "get", "--home", home, "--conversation", id); err == nil {
		t.Fatal("null config accepted")
	}
}

func TestGoalsOperatorKnownBudgetResumeRequestsWorkWithoutProvider(t *testing.T) {
	home, id := goalOperatorHome(t)
	if _, _, err := goalOperatorCall(t, "clear", "--home", home, "--conversation", id); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := h.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.GoalCreate(context.Background(), "fresh explicitly requested work", 100, true); err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Harness: h}
	if err = runtime.SuspendGoal(context.Background(), id, "paused by owner"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	out, _, err := goalOperatorCall(t, "resume", "--home", home, "--conversation", id)
	if err != nil || strings.Contains(out, "paused by owner") || !strings.Contains(out, `"status":"active"`) {
		t.Fatalf("provider-free work resume %s %v", out, err)
	}
	// Reopening verifies no provider call/accounting was fabricated by admission.
	db, err = store.Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err = harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err = h.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	g, err := v.GoalGet(context.Background())
	if err != nil || g.TokensUsed != 0 || g.Turns != 0 || g.Status != "active" {
		t.Fatalf("resume invented usage %#v %v", g, err)
	}
}

func TestGoalsOperatorRefusesOffResident(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"provider":"unavailable","model":"unavailable"}`), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "state.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.New(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := h.View(id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = view.GoalCreate(ctx, "synthetic goal", 0, true); err != nil {
		t.Fatal(err)
	}
	runtime := &engine.Engine{Store: db, Harness: h}
	if err = runtime.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = runtime.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	db.Close()
	dump := func() string {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.Query(`SELECT key, value FROM state ORDER BY key`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out strings.Builder
		for rows.Next() {
			var key, value string
			if err = rows.Scan(&key, &value); err != nil {
				t.Fatal(err)
			}
			out.WriteString(key + "=" + value + "\n")
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	before := dump()
	for _, action := range []string{"pause", "resume", "clear"} {
		if out, _, err := goalOperatorCall(t, action, "--home", home, "--conversation", id); !errors.Is(err, engine.ErrResidentOff) || out != "" {
			t.Fatalf("%s on Off: %s %v", action, out, err)
		}
	}
	if out, _, err := goalOperatorCall(t, "get", "--home", home, "--conversation", id); err != nil || !strings.Contains(out, `"status":"active"`) {
		t.Fatalf("get on Off: %s %v", out, err)
	}
	if after := dump(); after != before {
		t.Fatalf("Off state changed:\n%s\n---\n%s", before, after)
	}
}
