package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestRunEventsTimingAndPurge(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conversations := make([]string, 2)
	runs := make([]string, 2)
	for i := range conversations {
		if conversations[i], err = s.CreateConversation(ctx); err != nil {
			t.Fatal(err)
		}
		if runs[i], err = s.StartRunWithInput(ctx, conversations[i], "hi", nil, ""); err != nil {
			t.Fatal(err)
		}
		for _, event := range []RunEvent{
			{RunID: runs[i], ConversationID: conversations[i], Kind: "model", Status: "ok", StartedNS: 100, FinishedNS: 400, Detail: "p/m"},
			{RunID: runs[i], ConversationID: conversations[i], Kind: "tool", Status: "error", StartedNS: 400, FinishedNS: 450, Detail: "python_repl"},
			{RunID: runs[i], ConversationID: conversations[i], Kind: "model", Status: "ok", StartedNS: 500, FinishedNS: 600, Detail: "p/m"},
		} {
			if err = s.RecordRunEvent(ctx, event); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.FinishRun(ctx, runs[i], "completed", &Message{Role: "assistant", Text: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.RecordRunEvent(ctx, RunEvent{RunID: runs[0], ConversationID: conversations[0], Kind: "other", Status: "ok"}); err == nil {
		t.Fatal("invalid kind accepted")
	}
	got, err := s.RecentRuns(ctx, conversations[0], 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	r := got[0]
	if r.RunID != runs[0] || r.Status != "completed" || r.ModelCalls != 2 || r.ModelNS != 400 || r.ToolCalls != 1 || r.ToolNS != 50 || r.Failed != 1 {
		t.Fatalf("aggregate %+v", r)
	}
	if r.StartedNS == 0 || r.FinishedNS < r.StartedNS {
		t.Fatalf("run timestamps %+v", r)
	}
	// Runs without timestamps fall back to their first and last event.
	if _, err = s.db.ExecContext(ctx, "UPDATE runs SET started_ns=NULL,finished_ns=NULL WHERE id=?", runs[0]); err != nil {
		t.Fatal(err)
	}
	if got, err = s.RecentRuns(ctx, conversations[0], 5); err != nil || got[0].StartedNS != 100 || got[0].FinishedNS != 600 {
		t.Fatalf("fallback %+v %v", got, err)
	}
	if err = s.PurgeConversation(ctx, conversations[0]); err != nil {
		t.Fatal(err)
	}
	if events, err := s.RunEvents(ctx, runs[0]); err != nil || len(events) != 0 {
		t.Fatalf("purged events remain: %+v %v", events, err)
	}
	if events, err := s.RunEvents(ctx, runs[1]); err != nil || len(events) != 3 {
		t.Fatalf("other conversation lost events: %+v %v", events, err)
	}
	if _, err = s.RecentRuns(ctx, conversations[0], 5); err == nil {
		t.Fatal("purged conversation readable")
	}
}

func TestRecentRunsOrderAndLegacyRunsMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE conversations (id TEXT PRIMARY KEY NOT NULL);
CREATE TABLE runs (id TEXT PRIMARY KEY NOT NULL, conversation_id TEXT NOT NULL REFERENCES conversations(id), status TEXT NOT NULL, input_key TEXT, final_message_id INTEGER);
INSERT INTO conversations(id) VALUES ('c');
INSERT INTO runs(id,conversation_id,status) VALUES ('old','c','completed');`)
	legacy.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	newer, err := s.StartRunWithInput(ctx, "c", "hi", nil, "task:w1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.RecentRuns(ctx, "c", 5)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].RunID != newer || got[0].Status != "running" || got[0].InputKey != "task:w1" || got[0].StartedNS == 0 || got[0].FinishedNS != 0 {
		t.Fatalf("newest run %+v", got[0])
	}
	if got[1].RunID != "old" || got[1].StartedNS != 0 || got[1].ModelCalls != 0 {
		t.Fatalf("legacy run %+v", got[1])
	}
	if got, err = s.RecentRuns(ctx, "c", 1); err != nil || len(got) != 1 || got[0].RunID != newer {
		t.Fatalf("limit %+v %v", got, err)
	}
	if _, err = s.RecentRuns(ctx, "c", 0); err == nil {
		t.Fatal("zero limit accepted")
	}
}

// Intermediate builds created run_events without ON DELETE CASCADE; purge must still work.
func TestPurgeRunEventsWithoutCascade(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.ExecContext(ctx, `DROP TABLE run_events; CREATE TABLE run_events (id INTEGER PRIMARY KEY AUTOINCREMENT, run_id TEXT NOT NULL REFERENCES runs(id), conversation_id TEXT NOT NULL, kind TEXT NOT NULL, status TEXT NOT NULL, started_ns INTEGER NOT NULL, finished_ns INTEGER NOT NULL, detail TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, id, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "ok", Detail: "p/m"}); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, run, "completed", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeConversation(ctx, id); err != nil {
		t.Fatal(err)
	}
	if events, err := s.RunEvents(ctx, run); err != nil || len(events) != 0 {
		t.Fatalf("events remain: %+v %v", events, err)
	}
}

func TestFailureNoteFollowsSteeredInputToItsRun(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conversation, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRunWithInput(ctx, conversation, "primary", nil, "task:primary")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendRunInput(ctx, run, "task:steered", "steered", nil); err != nil {
		t.Fatal(err)
	}
	for _, event := range []RunEvent{{Kind: "model", Status: "error", Detail: "provider failed: UPSTREAM-SECRET-7f3a"}, {Kind: "host", Status: "ok", Detail: HostStopPrefix + "paused"}} {
		event.RunID, event.ConversationID = run, conversation
		if err = s.RecordRunEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.FailRun(ctx, run, FailureExecute); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"task:primary", "task:steered"} {
		if note, err := s.FailureNote(ctx, key); err != nil || note != FailureExecute {
			t.Fatalf("%s: failure note %q %v", key, note, err)
		}
		if note, err := s.HostStopNote(ctx, key); err != nil || note != "paused" {
			t.Fatalf("%s: host stop note %q %v", key, note, err)
		}
	}
	if note, err := s.FailureNote(ctx, "task:unknown"); err != nil || note != "" {
		t.Fatalf("unknown key note %q %v", note, err)
	}
	runs, err := s.RecentRuns(ctx, conversation, 1)
	if err != nil || runs[0].Status != "failed" || runs[0].ModelCalls != 1 || runs[0].Failed != 1 {
		t.Fatalf("failed run %+v %v", runs, err)
	}
}

func TestFailRunRollsBackWithItsStatus(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRunWithInput(ctx, conversation, "primary", nil, "task:primary")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FailRun(ctx, run, "model/provider UPSTREAM-SECRET-7f3a"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("unknown label accepted: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `CREATE TRIGGER block_finish BEFORE UPDATE ON runs BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.FailRun(ctx, run, FailureModelProvider); err == nil {
		t.Fatal("blocked finish committed")
	}
	if _, err = s.db.ExecContext(ctx, `DROP TRIGGER block_finish`); err != nil {
		t.Fatal(err)
	}
	if events, err := s.RunEvents(ctx, run); err != nil || len(events) != 0 {
		t.Fatalf("events after rollback %+v %v", events, err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if count, err := s.RecoverInterrupted(ctx); err != nil || count != 1 {
		t.Fatalf("recovered %d %v", count, err)
	}
	runs, err := s.RecentRuns(ctx, conversation, 1)
	if err != nil || runs[0].Status != "interrupted" {
		t.Fatalf("recovered run %+v %v", runs, err)
	}
	if note, err := s.FailureNote(ctx, "task:primary"); err != nil || note != "" {
		t.Fatalf("interrupted run failure note %q %v", note, err)
	}
}

func TestRunSummariesNameTheFailure(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, input := range []string{"one", "two", "three"} {
		run, err := s.StartRunWithInput(ctx, id, input, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, run)
		if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "error", StartedNS: 1, FinishedNS: 2, Detail: "p/m→served error: private text"}); err != nil {
			t.Fatal(err)
		}
		switch input {
		case "one":
			err = s.FailRun(ctx, run, FailureModelLimit)
		case "two":
			err = s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "ok"})
		case "three": // a label of a newer version
			if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: id, Kind: "host", Status: "ok", StartedNS: 3, FinishedNS: 3, Detail: FailurePrefix + "model/unknown"}); err == nil {
				err = s.FinishRun(ctx, run, "failed", nil)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RunSummaries(ctx, id, runs)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, want := range [][2]string{{FailureModelLimit, "p/m"}, {"", ""}, {"", "p/m"}} {
		if got[i].Failure != want[0] || got[i].Model != want[1] {
			t.Fatalf("run %d: %+v, want %q", i, got[i], want)
		}
	}
}
