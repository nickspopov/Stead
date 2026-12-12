package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestReflectionHostDetailsScope(t *testing.T) {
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
	type span struct {
		run         string
		first, last int64
	}
	start := func(conversation string, details ...string) span {
		t.Helper()
		run, first, err := s.StartRunMessage(ctx, conversation, Message{Role: "user", Text: "hi"}, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, detail := range details {
			if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: conversation, Kind: "host", Status: "ok", Detail: detail}); err != nil {
				t.Fatal(err)
			}
		}
		return span{run, first, first}
	}
	finish := func(sp span) span {
		t.Helper()
		last, err := s.FinishRunMessage(ctx, sp.run, "completed", &Message{Role: "assistant", Text: "ok"})
		if err != nil {
			t.Fatal(err)
		}
		sp.last = last
		return sp
	}
	methods := []string{"memory.read", "memory.search"}
	a := finish(start(id, "memory.read ok", "memory.write ok", HostStopPrefix+"note"))
	b := finish(start(id, "memory.search ok empty", "memory.read error"))
	finish(start(other, "memory.read ok"))
	running := start(id, "memory.search ok matches=2")
	for _, tc := range []struct {
		name        string
		first, last int64
		want        []string
	}{
		{"both finished runs", a.first, b.last, []string{"memory.read ok", "memory.search ok empty", "memory.read error"}},
		{"run straddling the window start", a.last, b.last, []string{"memory.search ok empty", "memory.read error"}},
		{"run straddling the window end", a.first, b.first, []string{"memory.read ok"}},
		{"running run", running.first, running.last, nil},
	} {
		got, err := s.ReflectionHostDetails(ctx, id, tc.first, tc.last, methods)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("%s: %q %v", tc.name, got, err)
		}
	}
}
