package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestOwnerInstructionsRoundTripAndConflict(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	got, err := s.OwnerInstructions(ctx)
	if err != nil {
		t.Fatalf("empty read: %v", err)
	}
	if got.Text != "" || got.Revision != 0 {
		t.Fatalf("expected empty rev 0, got %+v", got)
	}

	first, err := s.SetOwnerInstructions(ctx, 0, "Be concise.")
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	if first.Text != "Be concise." || first.Revision != 1 {
		t.Fatalf("unexpected first save: %+v", first)
	}

	// Stale revision is refused and stored text is untouched.
	if _, err := s.SetOwnerInstructions(ctx, 0, "Stale write"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	got, err = s.OwnerInstructions(ctx)
	if err != nil || got != first {
		t.Fatalf("after conflict: got %+v, err %v", got, err)
	}

	// Clearing back to empty advances revision.
	cleared, err := s.SetOwnerInstructions(ctx, 1, "")
	if err != nil {
		t.Fatalf("clear save: %v", err)
	}
	if cleared.Text != "" || cleared.Revision != 2 {
		t.Fatalf("unexpected cleared: %+v", cleared)
	}
}

func TestOwnerInstructionsValidation(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	// 8000 multibyte runes is valid (exceeds 8000 bytes, equals 8000 runes).
	exact := strings.Repeat("é", MaxOwnerInstructionsRunes)
	saved, err := s.SetOwnerInstructions(ctx, 0, exact)
	if err != nil {
		t.Fatalf("8000 runes should succeed: %v", err)
	}
	if saved.Text != exact {
		t.Fatalf("saved text mismatch")
	}

	for _, tc := range []struct {
		name string
		text string
	}{
		{"too_long", strings.Repeat("a", MaxOwnerInstructionsRunes+1)},
		{"nul", "hello\x00world"},
		{"invalid_utf8", string([]byte{0xff, 0xfe})},
	} {
		if _, err := s.SetOwnerInstructions(ctx, saved.Revision, tc.text); !errors.Is(err, ErrInvalidState) {
			t.Errorf("%s: expected ErrInvalidState, got %v", tc.name, err)
		}
	}
	if _, err := s.SetOwnerInstructions(ctx, -1, "ok"); !errors.Is(err, ErrInvalidState) {
		t.Errorf("negative revision: expected ErrInvalidState, got %v", err)
	}
}

func TestOwnerInstructionsUnreadable(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"null", "null"},
		{"unknown_field", `{"text":"ok","revision":1,"extra":true}`},
		{"negative_rev", `{"text":"ok","revision":-1}`},
		{"stored_nul", `{"text":"bad\u0000text","revision":1}`},
		{"wrong_type", `{"text":123,"revision":1}`},
	} {
		if err := s.PutState(ctx, OwnerInstructionsKey, json.RawMessage(tc.raw)); err != nil {
			t.Fatalf("%s: put state: %v", tc.name, err)
		}
		if _, err := s.OwnerInstructions(ctx); !errors.Is(err, ErrOwnerInstructionsUnreadable) {
			t.Errorf("%s: read expected ErrOwnerInstructionsUnreadable, got %v", tc.name, err)
		}
		if _, err := s.SetOwnerInstructions(ctx, 1, "fix"); !errors.Is(err, ErrOwnerInstructionsUnreadable) {
			t.Errorf("%s: write expected ErrOwnerInstructionsUnreadable, got %v", tc.name, err)
		}
	}
}

func TestReplaceDamagedOwnerInstructions(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	// Refused on absent record.
	if _, err := s.ReplaceDamagedOwnerInstructions(ctx, "fresh"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("absent: expected ErrOwnerInstructionsConflict, got %v", err)
	}

	// Refused on healthy record (cannot bypass a conflict).
	saved, err := s.SetOwnerInstructions(ctx, 0, "healthy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceDamagedOwnerInstructions(ctx, "overwrite"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("healthy: expected ErrOwnerInstructionsConflict, got %v", err)
	}
	got, err := s.OwnerInstructions(ctx)
	if err != nil || got != saved {
		t.Fatalf("healthy record was modified: got %+v, err %v", got, err)
	}

	// Succeeds on damaged record and restores revision 1.
	if err := s.PutState(ctx, OwnerInstructionsKey, json.RawMessage(`{"text":"bad","revision":3,"extra":1}`)); err != nil {
		t.Fatal(err)
	}
	replaced, err := s.ReplaceDamagedOwnerInstructions(ctx, "recovered text")
	if err != nil {
		t.Fatalf("replace damaged: %v", err)
	}
	if replaced.Text != "recovered text" || replaced.Revision != 1 {
		t.Fatalf("unexpected replaced: %+v", replaced)
	}
	got, err = s.OwnerInstructions(ctx)
	if err != nil || got != replaced {
		t.Fatalf("read after replace: got %+v, err %v", got, err)
	}
}
