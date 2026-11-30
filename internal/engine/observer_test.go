package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

func TestHubReplayOverflowAndResync(t *testing.T) {
	hub := NewHub()
	hub.Observe(Event{Kind: EventRunStarted, ConversationID: "a"})
	hub.Observe(Event{Kind: EventMessageAppended, ConversationID: "a"})
	sub, ok := hub.Subscribe(1, 4)
	if !ok {
		t.Fatal("covered cursor rejected")
	}
	if got := <-sub.Events(); got.Seq != 2 || got.Kind != EventMessageAppended {
		t.Fatalf("replay = %+v", got)
	}
	if _, ok = hub.Subscribe(99, 4); ok {
		t.Fatal("future cursor accepted")
	}
	current, ok := hub.Subscribe(hub.Seq(), 2)
	if !ok {
		t.Fatal("current cursor rejected")
	}
	for i := 0; i < 3; i++ {
		hub.Observe(Event{Kind: EventToolStarted})
	}
	drained := 0
	for range current.Events() {
		drained++
	}
	if drained != 2 || !current.Overflowed() {
		t.Fatalf("drained=%d overflowed=%v", drained, current.Overflowed())
	}
	for i := 0; i < hubReplayEvents; i++ {
		hub.Observe(Event{Kind: EventToolFinished})
	}
	if _, ok = hub.Subscribe(1, 4); ok {
		t.Fatal("expired cursor accepted")
	}
	sub.Close()
	sub.Close()
}

type recorder struct{ events []Event }

func (r *recorder) Observe(event Event) { r.events = append(r.events, event) }

func TestEngineEmitsPostCommitEventsForPythonRun(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	seen := &recorder{}
	e := &Engine{Store: db, Provider: &scripted{t: t}, Observer: seen, Config: Config{Python: python, KernelScript: script, Provider: "test", Model: "test"}}
	defer e.Close()
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(context.Background(), id, "compute"); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range seen.events {
		if event.ConversationID != id || event.RunID == "" {
			t.Fatalf("event scope = %+v", event)
		}
		kinds = append(kinds, event.Kind+":"+event.Role+event.ToolCallID)
	}
	want := []string{
		"message.appended:user", "run.started:",
		"message.appended:assistant", "message.appended:assistantcell1",
		"tool.started:cell1", "message.appended:toolcell1", "tool.finished:cell1",
		"message.appended:assistant", "run.finished:",
	}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds = %v", kinds)
		}
	}
	if last := seen.events[len(seen.events)-1]; last.Status != "completed" {
		t.Fatalf("finish = %+v", last)
	}
	checkAppendedIDs(t, e, id, seen, 0)
}

// checkAppendedIDs asserts that message.appended events name the committed
// rows after message id after, once each and in order.
func checkAppendedIDs(t *testing.T, e *Engine, id string, seen *recorder, after int64) {
	t.Helper()
	stored, _, err := e.Store.MessagesAfter(context.Background(), id, after, 50, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, event := range seen.events {
		if event.Kind == EventMessageAppended {
			got = append(got, fmt.Sprintf("%d:%s:%s:%s", event.MessageID, event.Role, event.ToolCallID, event.RunID))
		}
	}
	for _, m := range stored {
		want = append(want, fmt.Sprintf("%d:%s:%s:%s", m.ID, m.Role, m.ToolCallID, m.RunID))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("message.appended %v, stored %v", got, want)
	}
}

func TestMessageAppendedIDsForRepairAndSteeredRows(t *testing.T) {
	ctx := context.Background()
	e := sessionEngine(t)
	e.Provider = textProvider("ok")
	id, _ := e.StartConversation(ctx)
	if err := e.Store.Append(ctx, id, store.Message{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":""}`}); err != nil {
		t.Fatal(err)
	}
	seen := &recorder{}
	e.Observer = seen
	sent := false
	_, err := e.RespondSteered(ctx, id, "slack:L1:1", "first", nil, func(context.Context, bool) ([]input.SteeringInput, error) {
		if sent {
			return nil, nil
		}
		sent = true
		return []input.SteeringInput{{InputKey: "slack:L1:2", Text: "second"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// repair row, input, steered input, final answer
	checkAppendedIDs(t, e, id, seen, 1)
	if len(seen.events) == 0 || seen.events[0].MessageID != 2 {
		t.Fatalf("events %+v", seen.events)
	}
}
