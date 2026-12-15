package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestMessagesFromReadsOneConversationFromBoundary(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	a, b := conversation(t, s), conversation(t, s)
	var ids []int64
	for i, id := range []string{a, b, a, a} {
		got, err := s.AppendBatch(ctx, id, []Message{{Role: "user", Text: string(rune('w' + i)), Source: Source{Kind: "owner"}}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, got[0])
	}
	window, err := s.MessagesFrom(ctx, a, ids[2])
	if err != nil || len(window) != 2 || window[0].ID != ids[2] || window[1].ID != ids[3] || window[0].Text != "y" || window[0].Source.Kind != "owner" {
		t.Fatalf("window %+v %v", window, err)
	}
	if all, err := s.MessagesFrom(ctx, a, 0); err != nil || len(all) != 3 {
		t.Fatalf("whole conversation %d %v", len(all), err)
	}
	if m, err := s.ConversationMessage(ctx, a, ids[0]); err != nil || m.Text != "w" {
		t.Fatalf("message %+v %v", m, err)
	}
	if _, err := s.ConversationMessage(ctx, a, ids[1]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other conversation's message: %v", err)
	}
	if _, err := s.MessagesFrom(ctx, "missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
}

func TestResidentWindowReadsTimesAndProbesAdjacency(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	a, b := conversation(t, s), conversation(t, s)
	var ids []int64
	for _, id := range []string{a, b, a, b, a} {
		got, err := s.AppendBatch(ctx, id, []Message{{Role: "user", Text: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, got[0])
	}
	timed, err := s.TimedMessagesFrom(ctx, a, ids[2])
	if err != nil || len(timed) != 2 || timed[0].CreatedNS == 0 {
		t.Fatalf("timed window %+v %v", timed, err)
	}
	if plain, err := s.MessagesFrom(ctx, a, ids[2]); err != nil || plain[0].CreatedNS != 0 {
		t.Fatalf("MessagesFrom output changed: %+v %v", plain, err)
	}
	next, err := s.NextMessageIDs(ctx, a, []int64{0, ids[0], ids[2], ids[4]})
	if err != nil || !reflect.DeepEqual(next, []int64{ids[0], ids[2], ids[4], 0}) {
		t.Fatalf("next %v %v", next, err)
	}
	times, err := s.MessageTimes(ctx, a, []int64{ids[4], ids[1]})
	if err != nil || !reflect.DeepEqual(times, map[int64]int64{ids[4]: timed[1].CreatedNS}) {
		t.Fatalf("times %v %v", times, err)
	}
}
