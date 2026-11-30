package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestLatestModelUsage(t *testing.T) {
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
	other, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if usage, err := s.LatestModelUsage(ctx, id); err != nil || usage != (ModelUsage{}) {
		t.Fatalf("empty usage=%#v err=%v", usage, err)
	}
	run, err := s.StartRunWithInput(ctx, id, "hi", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	otherRun, err := s.StartRunWithInput(ctx, other, "hi", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		event RunEvent
		want  ModelUsage
	}{
		{RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "ok", StartedNS: 10, Detail: "p/m in=100 out=5"}, ModelUsage{"p/m", 100, 10}},
		{RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "ok", StartedNS: 20, Detail: "p/m→p/m-2 in=7 out=5 cache_read=300 cache_write=40"}, ModelUsage{"p/m", 347, 20}},
		{RunEvent{RunID: run, ConversationID: id, Kind: "tool", Status: "ok", StartedNS: 30, Detail: "python_repl"}, ModelUsage{"p/m", 347, 20}},
		{RunEvent{RunID: otherRun, ConversationID: other, Kind: "model", Status: "ok", StartedNS: 40, Detail: "p/m in=1 out=1"}, ModelUsage{"p/m", 347, 20}},
		{RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "error", StartedNS: 50, Detail: "p/m"}, ModelUsage{"p/m", 347, 20}},
	} {
		if err = s.RecordRunEvent(ctx, step.event); err != nil {
			t.Fatal(err)
		}
		if usage, err := s.LatestModelUsage(ctx, id); err != nil || usage != step.want {
			t.Fatalf("after %q usage=%#v err=%v, want %#v", step.event.Detail, usage, err, step.want)
		}
	}
}
