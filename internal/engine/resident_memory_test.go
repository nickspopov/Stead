package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestResidentSeesOtherConversationsMemoryEditsAtItsNextStepOnly(t *testing.T) {
	ctx := context.Background()
	e, _, parent := memoryModeEngine(t)
	id := "resident-1"
	settings := store.ResidentSettings{BudgetTokens: 8000, TailTokens: 400, SegmentTokens: 3000, FoldTokens: 500}
	if err := e.Store.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Append(ctx, id, store.Message{Role: "user", Text: "hello", Source: store.Source{Kind: "owner"}}); err != nil {
		t.Fatal(err)
	}
	first, err := e.Context.BuildStep(ctx, id, "base", settings)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.PutStates(ctx, first.Accept); err != nil {
		t.Fatal(err)
	}
	none, err := spawnWithRole(t, e, parent, `{"name":"coder","prompt":"brief","memory":"none"}`)
	if err != nil {
		t.Fatal(err)
	}
	history, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	// Other conversations edit memory while the Resident sleeps.
	for _, edit := range []func() error{
		func() error { return e.Memory.Write(ctx, "facts.md", "# Facts\n\nNEW-RULE\n", "replace rule") },
		func() error {
			return e.Memory.Write(ctx, "deferred/topic/a.md", "# Deferred\n\nEDITED\n", "edit deferred")
		},
		func() error { return e.Memory.Delete(ctx, "human.md", "delete") },
	} {
		if err = edit(); err != nil {
			t.Fatal(err)
		}
	}
	after, err := e.Store.Messages(ctx, id)
	if err != nil || len(after) != len(history) {
		t.Fatalf("memory edits woke the Resident: %d rows, was %d (%v)", len(after), len(history), err)
	}

	source := memorySource{e}
	current, err := source.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := source.ChangesAt(context.WithValue(ctx, memoryConversationKey{}, none.ID), first.Manifest.MemorySHA, current.Revision)
	if err != nil || hidden.Text != "" {
		t.Fatalf("memory none child saw changes %+v %v", hidden, err)
	}

	want := "- deferred/topic/a.md — changed\n- facts.md — changed\n- human.md — deleted\n"
	for attempt := range 2 { // a retry rebuilds the same step
		next, err := e.Context.BuildStep(ctx, id, "base", settings)
		if err != nil {
			t.Fatal(err)
		}
		if next.Manifest.MemorySHA != current.Revision || !strings.Contains(next.System, want) || !strings.Contains(next.System, "NEW-RULE") {
			t.Fatalf("attempt %d lacks the current memory and its changes:\n%s", attempt, next.System)
		}
		for _, stale := range []string{"ROOT-MARKER", "No personal facts", "EDITED"} {
			if strings.Contains(next.System, stale) {
				t.Fatalf("attempt %d shows %q:\n%s", attempt, stale, next.System)
			}
		}
	}
}
