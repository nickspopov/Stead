package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestVoiceChunksAppendIdempotentlyAndPageNewestFirst(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conv, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		call string
		seq  int
		text string
		want bool
		err  error
	}{
		{"c1", 0, "Owner: hi\n", true, nil},
		{"c1", 0, "Owner: hi\n", false, nil},
		{"c1", 0, "Owner: bye\n", false, ErrInvalidState},
		{"c1", 2, "gap", false, ErrInvalidState},
		{"c1", 1, "**Agent:** hello", true, nil},
		{"c1", -1, "x", false, ErrVoiceInvalid},
		{"c 1", 0, "x", false, ErrVoiceInvalid},
		{"c1", 2, "", false, ErrVoiceInvalid},
		{"c1", 2, "\xff", false, ErrVoiceInvalid},
		{"c1", 2, strings.Repeat("x", MaxVoiceChunkBytes+1), false, ErrVoiceInvalid},
	} {
		got, err := s.AppendVoice(ctx, conv, step.call, step.seq, step.text)
		if got != step.want || !errors.Is(err, step.err) {
			t.Fatalf("append %s/%d %q = %v %v, want %v %v", step.call, step.seq, step.text, got, err, step.want, step.err)
		}
	}
	if _, err = s.AppendVoice(ctx, "missing", "c1", 0, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation: %v", err)
	}
	if ok, err := s.AppendVoice(ctx, other, "c1", 0, "elsewhere"); !ok || err != nil {
		t.Fatalf("same call id in another conversation: %v %v", ok, err)
	}
	full := strings.Repeat("y", MaxVoiceChunkBytes)
	for seq := 0; seq < MaxVoiceCallBytes/MaxVoiceChunkBytes; seq++ {
		if _, err = s.AppendVoice(ctx, other, "big", seq, full); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.AppendVoice(ctx, other, "big", MaxVoiceCallBytes/MaxVoiceChunkBytes, "z"); !errors.Is(err, ErrVoiceFull) {
		t.Fatalf("call over the bound: %v", err)
	}

	for i := 2; i <= MaxVoicePageCalls+1; i++ {
		if _, err = s.AppendVoice(ctx, conv, fmt.Sprintf("c%d", i), 0, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	// A chunk of an older call arriving late keeps that call's place.
	if _, err = s.AppendVoice(ctx, conv, "c1", 2, " bye"); err != nil {
		t.Fatal(err)
	}
	page, next, err := s.VoiceCalls(ctx, conv, 0)
	if err != nil || len(page) != MaxVoicePageCalls || next == 0 || page[0].ID != fmt.Sprintf("c%d", MaxVoicePageCalls+1) || page[MaxVoicePageCalls-1].ID != "c2" || page[0].StartedNS == 0 {
		t.Fatalf("first page %+v next %d %v", page, next, err)
	}
	page, next, err = s.VoiceCalls(ctx, conv, next)
	if err != nil || len(page) != 1 || next != 0 || page[0].ID != "c1" || page[0].Text != "Owner: hi\n**Agent:** hello bye" {
		t.Fatalf("last page %+v next %d %v", page, next, err)
	}

	if err = s.PurgeConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	if page, _, err = s.VoiceCalls(ctx, conv, 0); err != nil || len(page) != 0 {
		t.Fatalf("after purge %+v %v", page, err)
	}
	if page, _, err = s.VoiceCalls(ctx, other, 0); err != nil || len(page) != 2 || page[1].Text != "elsewhere" {
		t.Fatalf("other conversation %+v %v", page, err)
	}
}
