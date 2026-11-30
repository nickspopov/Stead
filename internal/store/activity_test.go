package store

import (
	"context"
	"errors"
	"testing"
)

func TestToolActivityIsScopedMetadata(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	other := conversation(t, s)
	for _, row := range []struct{ id, role, name string }{{id, "assistant", "python_repl"}, {id, "tool", "python_repl"}, {other, "tool", "other"}, {id, "tool", "python_repl"}} {
		_, err := s.db.ExecContext(ctx, `INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments,provider_data,images) VALUES(?,?,'large private body','',?,'',NULL,NULL)`, row.id, row.role, row.name)
		if err != nil {
			t.Fatal(err)
		}
	}
	n, last, err := s.ToolActivity(ctx, id)
	if err != nil || n != 2 || last != "python_repl" {
		t.Fatalf("count=%d err=%v", n, err)
	}
	if _, _, err = s.ToolActivity(ctx, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing=%v", err)
	}
}
