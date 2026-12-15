package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestPutStatesAtomic(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PutStates(ctx, map[string]json.RawMessage{"projection": json.RawMessage(`"old"`), "receipt": json.RawMessage(`"old"`)}); err != nil {
		t.Fatal(err)
	}
	// Fail whichever update occurs second, independent of map iteration order.
	_, err = db.db.Exec(`CREATE TRIGGER fail_pair BEFORE UPDATE ON state WHEN (SELECT count(*) FROM state WHERE value='"new"')>0 BEGIN SELECT RAISE(ABORT, 'fixture failure'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.PutStates(ctx, map[string]json.RawMessage{"projection": json.RawMessage(`"new"`), "receipt": json.RawMessage(`"new"`)}); err == nil {
		t.Fatal("transaction should fail")
	}
	for _, key := range []string{"projection", "receipt"} {
		data, err := db.GetState(ctx, key)
		if err != nil || string(data) != `"old"` {
			t.Fatalf("partial publication %s %s %v", key, data, err)
		}
	}
}

func TestAppendBatchStatesCommitsRowsAndStatesTogether(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	call := []Message{{Role: "assistant", Text: "call", ToolCallID: "c1", ToolName: "python_repl"}}
	if _, err := s.AppendBatchStates(ctx, id, call, map[string]json.RawMessage{"accepted": json.RawMessage(`1`), "": json.RawMessage(`1`)}); err == nil {
		t.Fatal("empty key accepted")
	}
	if _, err := s.AppendBatchStates(ctx, id, call, map[string]json.RawMessage{"accepted": json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid state accepted")
	}
	if got := history(t, s, id); len(got) != 0 {
		t.Fatalf("rows of a failed batch: %+v", got)
	}
	if pending, err := s.PendingToolCalls(ctx, id); err != nil || len(pending) != 0 {
		t.Fatalf("pending tools of a failed batch: %+v %v", pending, err)
	}
	ids, err := s.AppendBatchStates(ctx, id, call, map[string]json.RawMessage{"accepted": json.RawMessage(`2`)})
	if err != nil || len(ids) != 1 {
		t.Fatalf("append %v %v", ids, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := history(t, reopened, id); len(got) != 1 || got[0].ID != ids[0] {
		t.Fatalf("reopened rows %+v", got)
	}
	if value, err := reopened.GetState(ctx, "accepted"); err != nil || string(value) != `2` {
		t.Fatalf("reopened state %s %v", value, err)
	}
}

func TestFinishRunMessageStatesWritesOnlyWithTheRun(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRun(ctx, id, "question")
	if err != nil {
		t.Fatal(err)
	}
	final := &Message{Role: "assistant", Text: "answer"}
	if _, err = s.FinishRunMessageStates(ctx, run, "completed", final, map[string]json.RawMessage{"accepted": json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid state accepted")
	}
	if status := runStatus(t, s, run); status != "running" || len(history(t, s, id)) != 1 {
		t.Fatalf("failed finish wrote: %s %+v", status, history(t, s, id))
	}
	finalID, err := s.FinishRunMessageStates(ctx, run, "completed", final, map[string]json.RawMessage{"accepted": json.RawMessage(`1`)})
	if err != nil || finalID == 0 {
		t.Fatalf("finish %d %v", finalID, err)
	}
	if _, err = s.FinishRunMessageStates(ctx, run, "completed", final, map[string]json.RawMessage{"accepted": json.RawMessage(`2`)}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("finish of a finished run: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if status := runStatus(t, reopened, run); status != "completed" {
		t.Fatalf("status %s", status)
	}
	if got := history(t, reopened, id); len(got) != 2 || got[1].ID != finalID {
		t.Fatalf("reopened rows %+v", got)
	}
	if value, err := reopened.GetState(ctx, "accepted"); err != nil || string(value) != `1` {
		t.Fatalf("reopened state %s %v", value, err)
	}
}
