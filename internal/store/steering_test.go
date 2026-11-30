package store

import (
	"context"
	"errors"
	"testing"
)

func TestSteeringInputsShareFinalAndSurviveReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRunWithInput(ctx, id, "first", nil, "root")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		added, err := s.AppendRunInput(ctx, run, "steer", "second", nil)
		if err != nil || added != (i == 0) {
			t.Fatalf("append %d: %v %v", i, added, err)
		}
	}
	if got := history(t, s, id); len(got) != 2 {
		t.Fatalf("duplicate history: %#v", got)
	}
	other, err := s.StartRun(ctx, id, "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendRunInput(ctx, other, "steer", "wrong", nil); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reuse %v", err)
	}
	if err = s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "combined"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, key := range []string{"root", "steer"} {
		text, ok, err := s.CompletedResponse(ctx, key)
		if err != nil || !ok || text != "combined" {
			t.Fatalf("receipt %s: %q %v %v", key, text, ok, err)
		}
		duplicate, err := s.StartRunWithInput(ctx, id, "never replay", nil, key)
		if duplicate != run || !errors.Is(err, ErrInvalidState) {
			t.Fatalf("duplicate %q %v", duplicate, err)
		}
	}
	if _, err = s.AppendRunInput(ctx, run, "late", "must not persist", nil); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("late input %v", err)
	}
}

func TestCancelledSteeringInputsHaveNoCompletedReceipt(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id := conversation(t, s)
	run, err := s.StartRunWithInput(ctx, id, "first", nil, "root")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendRunInput(ctx, run, "steer", "second", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, run, "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"root", "steer"} {
		if _, ok, err := s.CompletedResponse(ctx, key); err != nil || ok {
			t.Fatalf("cancel receipt %s: %v %v", key, ok, err)
		}
	}
}
