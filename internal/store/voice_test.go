package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func owner(start int64, text string) VoiceFrame {
	return VoiceFrame{Speaker: VoiceOwner, StartMS: start, EndMS: start + 100, Text: text}
}

func TestVoiceFramesAppendIdempotentlyAndPageNewestFirst(t *testing.T) {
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
	hi := []VoiceFrame{owner(0, "hi"), {Speaker: VoiceDelegation, StartMS: 150, EndMS: 150, RequestID: "desktop-1a"}}
	hello := []VoiceFrame{{Speaker: VoiceAssistant, StartMS: 120, EndMS: 900, Text: "hello"}}
	for _, step := range []struct {
		name   string
		call   string
		seq    int
		frames []VoiceFrame
		want   bool
		err    error
	}{
		{"first", "c1", 0, hi, true, nil},
		{"repeat", "c1", 0, hi, false, nil},
		{"other frames", "c1", 0, hello, false, ErrInvalidState},
		{"gap", "c1", 2, hello, false, ErrInvalidState},
		{"next", "c1", 1, hello, true, nil},
		{"negative seq", "c1", -1, hello, false, ErrVoiceInvalid},
		{"call id", "c 1", 0, hello, false, ErrVoiceInvalid},
		{"empty batch", "c1", 2, nil, false, ErrVoiceInvalid},
		{"batch frames", "c1", 2, make([]VoiceFrame, MaxVoiceBatchFrames+1), false, ErrVoiceInvalid},
		{"batch text", "c1", 2, []VoiceFrame{owner(0, strings.Repeat("x", MaxVoiceChunkBytes)), owner(0, "x")}, false, ErrVoiceInvalid},
		{"speaker", "c1", 2, []VoiceFrame{{Speaker: "system", Text: "x"}}, false, ErrVoiceInvalid},
		{"empty text", "c1", 2, []VoiceFrame{owner(0, "")}, false, ErrVoiceInvalid},
		{"bad utf-8", "c1", 2, []VoiceFrame{owner(0, "\xff")}, false, ErrVoiceInvalid},
		{"nul", "c1", 2, []VoiceFrame{owner(0, "a\x00")}, false, ErrVoiceInvalid},
		{"text with request", "c1", 2, []VoiceFrame{{Speaker: VoiceAssistant, Text: "x", RequestID: "r1"}}, false, ErrVoiceInvalid},
		{"delegation text", "c1", 2, []VoiceFrame{{Speaker: VoiceDelegation, Text: "x", RequestID: "r1"}}, false, ErrVoiceInvalid},
		{"delegation request", "c1", 2, []VoiceFrame{{Speaker: VoiceDelegation, RequestID: "r/1"}}, false, ErrVoiceInvalid},
		{"negative time", "c1", 2, []VoiceFrame{{Speaker: VoiceOwner, StartMS: -1, EndMS: 5, Text: "x"}}, false, ErrVoiceInvalid},
		{"end before start", "c1", 2, []VoiceFrame{{Speaker: VoiceOwner, StartMS: 5, EndMS: 4, Text: "x"}}, false, ErrVoiceInvalid},
	} {
		got, err := s.AppendVoice(ctx, conv, step.call, step.seq, step.frames, 0)
		if got != step.want || !errors.Is(err, step.err) {
			t.Fatalf("%s: %v %v, want %v %v", step.name, got, err, step.want, step.err)
		}
	}
	if _, err = s.AppendVoice(ctx, "missing", "c1", 0, hello, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation: %v", err)
	}
	if ok, err := s.AppendVoice(ctx, other, "c1", 0, hello, 0); !ok || err != nil {
		t.Fatalf("same call id in another conversation: %v %v", ok, err)
	}

	// The call bounds count frame text and frames, not the stored JSON.
	full := []VoiceFrame{owner(0, strings.Repeat("y", MaxVoiceChunkBytes))}
	for seq := 0; seq < MaxVoiceCallBytes/MaxVoiceChunkBytes; seq++ {
		if _, err = s.AppendVoice(ctx, other, "big", seq, full, 0); err != nil {
			t.Fatal(err)
		}
	}
	delegation := []VoiceFrame{{Speaker: VoiceDelegation, RequestID: "r1"}}
	if _, err = s.AppendVoice(ctx, other, "big", MaxVoiceCallBytes/MaxVoiceChunkBytes, delegation, 0); err != nil {
		t.Fatalf("frame without text in a call of full text: %v", err)
	}
	if _, err = s.AppendVoice(ctx, other, "big", MaxVoiceCallBytes/MaxVoiceChunkBytes+1, []VoiceFrame{owner(0, "z")}, 0); !errors.Is(err, ErrVoiceFull) {
		t.Fatalf("text over the bound: %v", err)
	}
	many := make([]VoiceFrame, MaxVoiceBatchFrames)
	for i := range many {
		many[i] = delegation[0]
	}
	for seq := 0; seq < MaxVoiceCallFrames/MaxVoiceBatchFrames; seq++ {
		if _, err = s.AppendVoice(ctx, other, "long", seq, many, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.AppendVoice(ctx, other, "long", MaxVoiceCallFrames/MaxVoiceBatchFrames, delegation, 0); !errors.Is(err, ErrVoiceFull) {
		t.Fatalf("frames over the bound: %v", err)
	}

	for i := 2; i <= MaxVoicePageCalls+1; i++ {
		if _, err = s.AppendVoice(ctx, conv, fmt.Sprintf("c%d", i), 0, []VoiceFrame{owner(0, fmt.Sprint(i))}, 0); err != nil {
			t.Fatal(err)
		}
	}
	// A batch of an older call arriving late keeps that call's place.
	bye := []VoiceFrame{owner(1000, "bye")}
	if _, err = s.AppendVoice(ctx, conv, "c1", 2, bye, 0); err != nil {
		t.Fatal(err)
	}
	page, next, err := s.VoiceCalls(ctx, conv, 0)
	if err != nil || len(page) != MaxVoicePageCalls || next == 0 || page[0].ID != fmt.Sprintf("c%d", MaxVoicePageCalls+1) || page[MaxVoicePageCalls-1].ID != "c2" || page[0].StartedNS == 0 {
		t.Fatalf("first page %+v next %d %v", page, next, err)
	}
	page, next, err = s.VoiceCalls(ctx, conv, next)
	want := append(append(append([]VoiceFrame{}, hi...), hello...), bye...)
	if err != nil || len(page) != 1 || next != 0 || page[0].ID != "c1" || page[0].Text != "" || !reflect.DeepEqual(page[0].Frames, want) {
		t.Fatalf("last page %+v next %d %v", page, next, err)
	}

	if err = s.PurgeConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	if page, _, err = s.VoiceCalls(ctx, conv, 0); err != nil || len(page) != 0 {
		t.Fatalf("after purge %+v %v", page, err)
	}
	// The two long calls fill the first page.
	if page, next, err = s.VoiceCalls(ctx, other, 0); err != nil || len(page) != 2 || page[0].ID != "long" || next == 0 {
		t.Fatalf("other conversation: %d calls next %d %v", len(page), next, err)
	}
	if page, next, err = s.VoiceCalls(ctx, other, next); err != nil || len(page) != 1 || next != 0 || !reflect.DeepEqual(page[0].Frames, hello) {
		t.Fatalf("other conversation last page %+v next %d %v", page, next, err)
	}
}

func TestVoicePagesStopAfterTheirByteBudget(t *testing.T) {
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
	full := []VoiceFrame{owner(0, strings.Repeat("y", MaxVoiceChunkBytes))}
	calls := MaxVoicePageBytes/MaxVoiceCallBytes + 1
	for c := range calls {
		for seq := 0; seq < MaxVoiceCallBytes/MaxVoiceChunkBytes; seq++ {
			if _, err = s.AppendVoice(ctx, conv, fmt.Sprintf("c%d", c), seq, full, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	page, next, err := s.VoiceCalls(ctx, conv, 0)
	if err != nil || len(page) != calls-1 || next != page[len(page)-1].Cursor || len(page[0].Frames) != MaxVoiceCallBytes/MaxVoiceChunkBytes {
		t.Fatalf("first page of %d calls next %d %v", len(page), next, err)
	}
	if page, next, err = s.VoiceCalls(ctx, conv, next); err != nil || len(page) != 1 || page[0].ID != "c0" || next != 0 {
		t.Fatalf("last page of %d calls next %d %v", len(page), next, err)
	}
}

func TestVoiceTextCallsBeforeFramesReadAsPlainText(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The table as the first voice release created it, with two text chunks.
	if _, err = s.db.Exec(`ALTER TABLE voice_chunks DROP COLUMN frames;
ALTER TABLE voice_chunks DROP COLUMN frame_total;
ALTER TABLE voice_chunks DROP COLUMN text_total;
INSERT INTO voice_chunks(conversation_id,call_id,seq,text,created_ns) VALUES (?1,'old',0,'Owner: hi'||char(10),1),(?1,'old',1,'Agent: {"speaker":"owner"}',2)`, conv); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for range 2 {
		if s, err = Open(path); err != nil {
			t.Fatal(err)
		}
		page, _, err := s.VoiceCalls(ctx, conv, 0)
		if err != nil || len(page) != 1 || page[0].Text != "Owner: hi\nAgent: {\"speaker\":\"owner\"}" || page[0].Frames != nil || page[0].StartedNS != 1 {
			t.Fatalf("text call %+v %v", page, err)
		}
		s.Close()
	}
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.AppendVoice(ctx, conv, "old", 2, []VoiceFrame{owner(0, "more")}, 0); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("frames into a text call: %v", err)
	}
	if ok, err := s.AppendVoice(ctx, conv, "new", 0, []VoiceFrame{owner(0, "hi")}, 0); !ok || err != nil {
		t.Fatalf("new call next to a text call: %v %v", ok, err)
	}
	page, _, err := s.VoiceCalls(ctx, conv, 0)
	if err != nil || len(page) != 2 || page[0].ID != "new" || len(page[0].Frames) != 1 || page[1].Text == "" {
		t.Fatalf("mixed page %+v %v", page, err)
	}
}

func TestAppendVoiceNeedsTheResidentOnAtTheCallEpoch(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AppendVoice(ctx, id, "c1", 0, []VoiceFrame{owner(0, "on")}, 1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err = s.AppendVoice(ctx, id, "c0", 0, []VoiceFrame{owner(0, "no epoch")}, 0); !errors.Is(err, ErrResidentNotOn) {
		t.Fatal(err)
	}
	for _, step := range []struct{ from, to string }{{ResidentOn, ResidentStopping}, {ResidentStopping, ResidentOff}} {
		if err = s.TransitionResident(ctx, id, 1, step.from, step.to); err != nil {
			t.Fatal(err)
		}
		if _, err = s.AppendVoice(ctx, id, "c1", 1, []VoiceFrame{owner(0, step.to)}, 1); !errors.Is(err, ErrResidentNotOn) {
			t.Fatal(step.to, err)
		}
	}
	if err = s.TransitionResident(ctx, id, 1, ResidentOff, ResidentOn); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendVoice(ctx, id, "c1", 1, []VoiceFrame{owner(0, "stale")}, 1); !errors.Is(err, ErrResidentNotOn) {
		t.Fatal(err)
	}
	if ok, err := s.AppendVoice(ctx, id, "c2", 0, []VoiceFrame{owner(0, "new")}, 2); !ok || err != nil {
		t.Fatal(ok, err)
	}
	ordinary, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendVoice(ctx, ordinary, "c1", 0, []VoiceFrame{owner(0, "x")}, 1); !errors.Is(err, ErrVoiceInvalid) {
		t.Fatal(err)
	}
}
