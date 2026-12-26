package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestOwnerInstructionsCASAndWhitespace(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	got, err := s.OwnerInstructions(ctx)
	if err != nil || got != "" {
		t.Fatalf("absent read: got %q, err %v", got, err)
	}

	// Whitespace-only is stored as "".
	saved, err := s.SetOwnerInstructions(ctx, strPtr(""), "   \n\t  ")
	if err != nil || saved != "" {
		t.Fatalf("whitespace save: got %q, err %v", saved, err)
	}

	saved, err = s.SetOwnerInstructions(ctx, strPtr(""), "Be concise.")
	if err != nil || saved != "Be concise." {
		t.Fatalf("first save: got %q, err %v", saved, err)
	}

	// Wrong base is refused and stored text is untouched.
	if _, err := s.SetOwnerInstructions(ctx, strPtr(""), "Stale write"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	if got, err := s.OwnerInstructions(ctx); err != nil || got != "Be concise." {
		t.Fatalf("after conflict: got %q, err %v", got, err)
	}

	// Clearing back to "" works with current text as base.
	cleared, err := s.SetOwnerInstructions(ctx, strPtr("Be concise."), "")
	if err != nil || cleared != "" {
		t.Fatalf("clear: got %q, err %v", cleared, err)
	}
}

func TestOwnerInstructionsValidation(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	exact := strings.Repeat("é", MaxOwnerInstructionsRunes)
	saved, err := s.SetOwnerInstructions(ctx, strPtr(""), exact)
	if err != nil || saved != exact {
		t.Fatalf("8000 runes should succeed: err %v", err)
	}

	for _, tc := range []struct {
		name string
		text string
	}{
		{"too_long", strings.Repeat("a", MaxOwnerInstructionsRunes+1)},
		{"nul", "hello\x00world"},
		{"invalid_utf8", string([]byte{0xff, 0xfe})},
	} {
		if _, err := s.SetOwnerInstructions(ctx, strPtr(exact), tc.text); !errors.Is(err, ErrInvalidState) {
			t.Errorf("%s: expected ErrInvalidState, got %v", tc.name, err)
		}
	}
}

func TestOwnerInstructionsDamagedFormsAndRepair(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	// Repair (base == nil) refused on absent record.
	if _, err := s.SetOwnerInstructions(ctx, nil, "fresh"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("repair on absent: expected conflict, got %v", err)
	}

	// Repair refused on healthy record.
	if _, err := s.SetOwnerInstructions(ctx, strPtr(""), "healthy"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetOwnerInstructions(ctx, nil, "bypass"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("repair on healthy: expected conflict, got %v", err)
	}

	// Every non-canonical/malformed present row is damaged.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty_string", ""},
		{"empty_object", "{}"},
		{"null", "null"},
		{"null_text", `{"text":null}`},
		{"unknown_field", `{"text":"ok","extra":true}`},
		{"duplicate_text", `{"text":"a","text":""}`},
		{"whitespace_only", `{"text":"   "}`},
		{"stored_nul", `{"text":"bad\u0000text"}`},
		{"lone_surrogate", `{"text":"\uD800"}`},
		{"invalid_utf8", "{\"text\":\"\xff\"}"},
		{"trailing_bracket", `{"text":"ok"}]`},
		{"extra_whitespace", `{ "text": "ok" }`},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, OwnerInstructionsKey, tc.raw); err != nil {
			t.Fatalf("%s: raw insert: %v", tc.name, err)
		}
		if _, err := s.OwnerInstructions(ctx); !errors.Is(err, ErrOwnerInstructionsUnreadable) {
			t.Errorf("%s: read expected ErrOwnerInstructionsUnreadable, got %v", tc.name, err)
		}
		if _, err := s.SetOwnerInstructions(ctx, strPtr(""), "fix"); !errors.Is(err, ErrOwnerInstructionsUnreadable) {
			t.Errorf("%s: normal write expected ErrOwnerInstructionsUnreadable, got %v", tc.name, err)
		}
	}

	// Repair succeeds on damaged record, and an old save against the pre-damage text is refused.
	repaired, err := s.SetOwnerInstructions(ctx, nil, "repaired text")
	if err != nil || repaired != "repaired text" {
		t.Fatalf("repair: got %q, err %v", repaired, err)
	}
	if _, err := s.SetOwnerInstructions(ctx, strPtr("healthy"), "old overwrite"); !errors.Is(err, ErrOwnerInstructionsConflict) {
		t.Fatalf("old save after repair: expected conflict, got %v", err)
	}
	if got, err := s.OwnerInstructions(ctx); err != nil || got != "repaired text" {
		t.Fatalf("after refused old save: got %q, err %v", got, err)
	}
}
