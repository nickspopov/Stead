package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
)

type eventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *eventLog) Observe(e Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) take() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.events
	l.events = nil
	return out
}

func replies(events []Event) []ResidentReply {
	var out []ResidentReply
	for _, e := range events {
		if e.Kind == EventResidentReply {
			out = append(out, *e.Reply)
		}
	}
	return out
}

func TestResidentReplyEvents(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	(&fakeTransport{}).wire(e)
	log := &eventLog{}
	e.Observer = log
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mark := func() [2]int64 {
		t.Helper()
		final, seq, err := e.Store.ResidentLocalReply(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return [2]int64{final, seq}
	}

	// Auto local: one local final event naming the final and its input.
	results = []provider.Result{{Text: "hello back"}}
	if _, err = e.Respond(ctx, id, "hello"); err != nil {
		t.Fatal(err)
	}
	got := replies(log.take())
	hello := inputID(t, e, id, "hello")
	if len(got) != 1 || got[0].Kind != "final" || got[0].Audience != "local" || got[0].TargetMessageID != hello || got[0].MessageID != mark()[0] {
		t.Fatalf("auto local %+v mark %v", got, mark())
	}
	before := mark()

	// Three quiet heartbeats: no reply event, the mark stays.
	for i := range 3 {
		results = []provider.Result{{Text: ""}}
		if _, err = e.RespondInput(ctx, id, fmt.Sprintf("task:beat%d", i), "[heartbeat pulse]"); err != nil {
			t.Fatal(err)
		}
	}
	if got := replies(log.take()); len(got) != 0 || mark() != before {
		t.Fatalf("quiet heartbeats %+v mark %v", got, mark())
	}

	// Manual Slack input: the final is not selected, no event.
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	manual := state.Settings
	manual.AutoReply = false
	if err = e.Store.UpdateResidentSettings(ctx, id, 1, state.Settings, manual); err != nil {
		t.Fatal(err)
	}
	results = []provider.Result{{Text: "will report later"}}
	if _, err = e.RespondInput(ctx, id, "slack:A:1", "come back with the result"); err != nil {
		t.Fatal(err)
	}
	if got := replies(log.take()); len(got) != 0 {
		t.Fatalf("manual final %+v", got)
	}
	slackInput := inputID(t, e, id, "come back with the result")

	// A later job turn answers the earlier Slack input and leaves a local
	// note: each action is reported when recorded, before its cell ends.
	results = []provider.Result{{ToolCalls: []provider.ToolCall{reviewCell("j1", actionCellPrelude+fmt.Sprintf(`t(stead.resident.reply, "the result", to=%d)
t(stead.resident.reply, "sent the result")
t(stead.resident.reply, "sent the result")`, slackInput))}}, {Text: ""}}
	if _, err = e.RespondInput(ctx, id, "task:job", "[job result]"); err != nil {
		t.Fatal(err)
	}
	events := log.take()
	got = replies(events)
	if len(got) != 2 || got[0].Kind != "message" || got[0].Audience != "slack" || got[0].TargetMessageID != slackInput || got[0].ActionID == "" ||
		got[1].Audience != "local" || got[1].TargetMessageID != 0 || got[1].ActionSeq != got[0].ActionSeq+1 {
		t.Fatalf("delayed actions %+v", got)
	}
	if mark() != [2]int64{before[0], got[1].ActionSeq} {
		t.Fatalf("mark after local action %v", mark())
	}
	for _, ev := range events {
		if ev.Kind == EventToolFinished {
			t.Fatal("an action event came after its cell finished")
		}
		if ev.Kind == EventResidentReply {
			break
		}
	}

	// Ordinary conversations never report replies.
	ordinary, err := e.Store.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results = []provider.Result{{Text: "plain"}}
	if _, err = e.Respond(ctx, ordinary, "hi"); err != nil {
		t.Fatal(err)
	}
	if got := replies(log.take()); len(got) != 0 {
		t.Fatalf("ordinary %+v", got)
	}
}
