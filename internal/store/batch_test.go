package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestAppendBatchAtomicCompletion(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	batch := []Message{
		{Role: "assistant", Text: "running tools", ProviderData: json.RawMessage(`{"opaque":"all calls"}`)},
		{Role: "assistant", ToolCallID: "one", ToolName: "python_repl", Arguments: `{"code":"1"}`},
		{Role: "assistant", ToolCallID: "two", ToolName: "python_repl", Arguments: `{"code":"2"}`},
	}
	execTestSQL(t, s, `CREATE TRIGGER reject_second_tool BEFORE INSERT ON messages WHEN NEW.tool_call_id = 'two' BEGIN SELECT RAISE(ABORT, 'injected batch failure'); END`)
	if _, err := s.AppendBatch(ctx, id, batch); err == nil {
		t.Fatal("partial batch accepted")
	}
	if got := history(t, s, id); len(got) != 0 {
		t.Fatalf("partial completion persisted: %#v", got)
	}
	execTestSQL(t, s, `DROP TRIGGER reject_second_tool`)
	invalid := append(append([]Message{}, batch...), Message{Role: "bad"})
	if _, err := s.AppendBatch(ctx, id, invalid); err == nil {
		t.Fatal("invalid role accepted")
	}
	if got := history(t, s, id); len(got) != 0 {
		t.Fatalf("invalid batch partially persisted: %#v", got)
	}
	if _, err := s.AppendBatch(ctx, "missing", batch); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.AppendBatch(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	want := history(t, s, id)
	if len(want) != len(batch) {
		t.Fatalf("batch history = %#v", want)
	}
	for i := range want {
		got := want[i]
		if got.ID <= 0 || (i > 0 && got.ID <= want[i-1].ID) {
			t.Fatal("batch order not preserved")
		}
		got.ID = 0
		if !reflect.DeepEqual(got, batch[i]) {
			t.Fatalf("batch row = %#v, want %#v", got, batch[i])
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := history(t, reopened, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened completion = %#v", got)
	}
}
