package store

import (
	"context"
	"math/rand/v2"
	"path/filepath"
	"testing"
)

// legacyPending is the history scan reconcileTools used before pending_tools.
func legacyPending(history []Message) map[string]string {
	pending := map[string]string{}
	for _, m := range history {
		if m.Role == "assistant" && m.ToolCallID != "" {
			pending[m.ToolCallID] = m.ToolName
		} else if m.Role == "tool" {
			delete(pending, m.ToolCallID)
		}
	}
	return pending
}

func checkPending(t *testing.T, s *Store, id string) {
	t.Helper()
	ctx := context.Background()
	history, err := s.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := s.PendingToolCalls(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	want := legacyPending(history)
	if len(calls) != len(want) {
		t.Fatalf("pending %v, legacy scan %v", calls, want)
	}
	for i, c := range calls {
		if name, ok := want[c.ToolCallID]; !ok || name != c.ToolName || i > 0 && c.ID <= calls[i-1].ID {
			t.Fatalf("pending %v, legacy scan %v", calls, want)
		}
	}
}

// Random interleavings of calls and results, with reused IDs, across two
// conversations: the trigger-maintained table and the one-time backfill of a
// legacy store both match the legacy scan.
func TestPendingToolsMatchLegacyScanLiveAndMigrated(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DROP TRIGGER pending_tools_call; DROP TRIGGER pending_tools_result; DROP TABLE pending_tools"); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	var ids [2]string
	for i := range ids {
		if ids[i], err = s.CreateConversation(ctx); err != nil {
			t.Fatal(err)
		}
	}
	write := func() {
		for range 300 {
			call := string(rune('a' + r.IntN(6)))
			m := Message{Role: "assistant", ToolCallID: call, ToolName: "python_repl"}
			switch r.IntN(4) {
			case 0:
				m.ToolName = "other"
			case 1:
				m.Role = "tool"
			case 2:
				m = Message{Role: "user", Text: "input"}
			}
			if err := s.Append(ctx, ids[r.IntN(2)], m); err != nil {
				t.Fatal(err)
			}
		}
	}
	write()
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range ids {
		checkPending(t, s, id)
	}
	write()
	for _, id := range ids {
		checkPending(t, s, id)
	}
}

func TestPendingToolsMigrateOnceAndFollowEveryWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(ctx, id, Message{Role: "assistant", ToolCallID: "open", ToolName: "python_repl"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DELETE FROM pending_tools"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if calls, err := s.PendingToolCalls(ctx, id); err != nil || len(calls) != 0 {
		t.Fatalf("existing table was backfilled again: %v %v", calls, err)
	}
	// A writer that bypasses insertMessage, such as an older binary, is tracked by the triggers.
	if _, err = s.db.Exec("INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments) VALUES (?,'assistant','','raw','python_repl','')", id); err != nil {
		t.Fatal(err)
	}
	if calls, err := s.PendingToolCalls(ctx, id); err != nil || len(calls) != 1 || calls[0].ToolCallID != "raw" {
		t.Fatalf("raw call not tracked: %v %v", calls, err)
	}
	if err = s.PurgeConversation(ctx, id); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = s.db.QueryRow("SELECT COUNT(*) FROM pending_tools").Scan(&left); err != nil || left != 0 {
		t.Fatalf("purge left %d pending rows: %v", left, err)
	}
}
