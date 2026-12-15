package engine

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

// A legacy store (before pending_tools) with a long resolved history and an
// interrupted two-call packet: after reopening, reconciliation repairs exactly
// the two calls once, in call order, and reads a bounded number of rows.
func TestReconcileToolsIsBoundedAndRepairsLegacyPacketOnce(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var history []store.Message
	for i := range 1000 {
		call := fmt.Sprintf("call-%d", i%7)
		history = append(history,
			store.Message{Role: "user", Text: "input"},
			store.Message{Role: "assistant", ToolCallID: call, ToolName: "python_repl", Arguments: `{"code":"1"}`},
			store.Message{Role: "tool", ToolCallID: call, ToolName: "python_repl", Text: `{"value":"1"}`},
			store.Message{Role: "assistant", Text: "done"})
	}
	history = append(history,
		store.Message{Role: "user", Text: "interrupted"},
		store.Message{Role: "assistant", ToolCallID: "call-3", ToolName: "python_repl", Arguments: `{"code":"2"}`},
		store.Message{Role: "assistant", ToolCallID: "fresh", ToolName: "python_repl", Arguments: `{"code":"3"}`})
	if _, err = st.AppendBatch(ctx, id, history); err != nil {
		t.Fatal(err)
	}
	st.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TRIGGER pending_tools_call; DROP TRIGGER pending_tools_result; DROP TABLE pending_tools"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, meter := openMeasuredArchive(t, path)
	defer st.Close()
	e := &Engine{Store: st}
	for range 2 {
		meter.reset()
		if err = e.reconcileTools(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := meter.snapshot(); got.Rows > 10 {
			t.Fatalf("reconcile read %+v", got)
		}
	}
	repaired, err := st.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	added := repaired[len(history):]
	if len(added) != 2 || added[0].ToolCallID != "call-3" || added[1].ToolCallID != "fresh" || added[0].Role != "tool" || added[0].Source.Event != "interrupted" {
		t.Fatalf("repairs: %+v", added)
	}
}
