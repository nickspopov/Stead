package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

func TestTimingCommandWhileRuntimeOwnsHome(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	statePath := filepath.Join(home, "state.sqlite")
	db, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.StartRunWithInput(ctx, id, "job", nil, "task:w1")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := db.RecentRuns(ctx, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := runs[0].StartedNS
	for _, event := range []store.RunEvent{
		{RunID: task, ConversationID: id, Kind: "model", Status: "ok", StartedNS: start + 1e9, FinishedNS: start + 3e9, Detail: "p/m"},
		{RunID: task, ConversationID: id, Kind: "tool", Status: "error", StartedNS: start + 3e9, FinishedNS: start + 4e9, Detail: "python_repl"},
	} {
		if err = db.RecordRunEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.FinishRun(ctx, task, "completed", nil); err != nil {
		t.Fatal(err)
	}
	running, err := db.StartRunWithInput(ctx, id, "hi", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RecordRunEvent(ctx, store.RunEvent{RunID: running, ConversationID: id, Kind: "model", Status: "ok", StartedNS: start, FinishedNS: start + 1e9, Detail: "p/m"}); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", statePath)
	if err != nil {
		t.Fatal(err)
	}
	// Fix the finish time so wall and idle are deterministic.
	_, err = raw.Exec(`UPDATE runs SET finished_ns=? WHERE id=?`, start+5e9, task)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	tasksDB, err := sql.Open("sqlite", filepath.Join(home, "tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = tasksDB.Exec(`CREATE TABLE work (id TEXT PRIMARY KEY, created_ns INTEGER NOT NULL, scheduled_ns INTEGER NOT NULL); INSERT INTO work VALUES ('w1', ?, ?)`, start-5e9, start-2e9)
	tasksDB.Close()
	if err != nil {
		t.Fatal(err)
	}
	owner, err := service.Acquire(home)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()

	var output, diagnostic bytes.Buffer
	if err = timingCommandIO(ctx, []string{"--home", home, "--conversation", id, "--json"}, &output, &diagnostic); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Runs []struct {
			RunID      string `json:"runId"`
			Status     string `json:"status"`
			FinishedNS int64  `json:"finishedNs"`
			ModelCalls int    `json:"modelCalls"`
			ToolNS     int64  `json:"toolNs"`
			WallNS     int64  `json:"wallNs"`
			IdleNS     int64  `json:"idleNs"`
			QueueNS    *int64 `json:"queueNs"`
		} `json:"runs"`
	}
	if err = json.Unmarshal(output.Bytes(), &result); err != nil || len(result.Runs) != 2 {
		t.Fatalf("%s %v", output.String(), err)
	}
	active, completed := result.Runs[0], result.Runs[1]
	if active.RunID != running || active.Status != "running" || active.FinishedNS != 0 || active.WallNS != 0 || active.QueueNS != nil || active.ModelCalls != 1 {
		t.Fatalf("running run %+v", active)
	}
	if completed.RunID != task || completed.ModelCalls != 1 || completed.ToolNS != 1e9 || completed.WallNS != 5e9 || completed.IdleNS != 2e9 || completed.QueueNS == nil || *completed.QueueNS != 2e9 {
		t.Fatalf("task run %+v", completed)
	}

	output.Reset()
	if err = timingCommandIO(ctx, []string{"--home", home, "--conversation", id}, &output, &diagnostic); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "RUN") {
		t.Fatalf("table:\n%s", output.String())
	}
	activeFields, completedFields := strings.Fields(lines[1]), strings.Fields(lines[2])
	// RUN STATUS STARTED(date time) FINISHED WALL MODEL TOOL IDLE QUEUE FAILED
	if activeFields[0] != running || activeFields[4] != "-" || activeFields[5] != "-" {
		t.Fatalf("running row should have no finish or wall: %q", lines[1])
	}
	if completedFields[0] != task || strings.Join(completedFields[6:], " ") != "5.0s 1/2.0s 1/1.0s 2.0s 2.0s 1" {
		t.Fatalf("completed row: %q", lines[2])
	}
	output.Reset()
	if err = timingCommandIO(ctx, []string{"--home", home, "--conversation", id, "--last", "1"}, &output, &diagnostic); err != nil || strings.Count(output.String(), "\n") != 2 {
		t.Fatalf("--last 1: %q %v", output.String(), err)
	}
	if err = timingCommandIO(ctx, []string{"--home", home, "--conversation", "missing"}, &bytes.Buffer{}, &diagnostic); err == nil {
		t.Fatal("unknown conversation accepted")
	}
}

func TestTimingCommandOnPreTimingHome(t *testing.T) {
	home := t.TempDir()
	legacy, err := sql.Open("sqlite", filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL); CREATE TABLE runs (id TEXT PRIMARY KEY NOT NULL, conversation_id TEXT NOT NULL, status TEXT NOT NULL); INSERT INTO conversations VALUES ('c')`)
	legacy.Close()
	if err != nil {
		t.Fatal(err)
	}
	err = timingCommandIO(context.Background(), []string{"--home", home, "--conversation", "c"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "has not been opened by a V2.3+ runtime yet") {
		t.Fatalf("unclear error: %v", err)
	}
}
