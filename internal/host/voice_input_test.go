package host_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// Voice input reaches the model as the owner's words followed by the host's
// voice note; the stored row, recall and later turns keep the words clean.
func TestVoiceInputReachesModelWithHostNoteOnly(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []provider.Request
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r)
		return provider.Result{Text: "ok"}, nil
	}}, "")
	conversation := f.create(t, "create", "voice")
	prior := "assistant: Send it to Anna?\nowner: no, not to Anna"
	voice := host.InputRequest{RequestID: "v-1", ConversationID: conversation, Text: "send the report", Voice: true, VoiceContext: prior}
	first, err := f.h.SendInput(ctx, voice)
	if err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "v-1", "completed")
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "t-1", ConversationID: conversation, Text: "thanks"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "t-1", "completed")

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("requests %d", len(requests))
	}
	spoken := requests[0].Messages[0].Text
	if !strings.HasPrefix(spoken, "send the report\n\n[host voice-input] ") || !strings.HasSuffix(spoken, strconv.Quote(prior)) || strings.Count(spoken, "[host voice-input]") != 1 {
		t.Fatalf("voice model input %q", spoken)
	}
	if strings.Contains(requests[0].System, "voice-input") {
		t.Fatal("voice note in the system prompt")
	}
	// The next turn repeats the voice row byte for byte and leaves typed input alone.
	if later := requests[1].Messages; later[0].Text != spoken || later[len(later)-1].Text != "thanks" {
		t.Fatalf("later request %q ... %q", later[0].Text, later[len(later)-1].Text)
	}

	rows, err := f.e.Store.Messages(ctx, conversation)
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	want := store.Source{Kind: "owner", Via: "voice", WorkID: first.WorkID, RequestID: "v-1", VoiceContext: prior}
	if rows[0].Text != "send the report" || rows[0].Source != want {
		t.Fatalf("stored voice row %q %+v", rows[0].Text, rows[0].Source)
	}
	if rows[2].Source.Via != "local" || rows[2].Source.VoiceContext != "" {
		t.Fatalf("typed row source %+v", rows[2].Source)
	}
	page, err := f.e.Store.RecallRead(ctx, conversation, rows[0].ID, 0, 0, 0, 0, store.DefaultRecallBytes)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Content != "send the report" || page.Messages[0].Source.Via != "voice" || page.Messages[0].Source.VoiceContext != "" {
		t.Fatalf("recall %+v %v", page, err)
	}

	again, err := f.h.SendInput(ctx, voice)
	if err != nil || !again.Duplicate || again.WorkID != first.WorkID {
		t.Fatalf("voice retry %+v %v", again, err)
	}
	changed := voice
	changed.VoiceContext = "something else"
	if _, err = f.h.SendInput(ctx, changed); err == nil {
		t.Fatal("request id reused with another voice context was admitted")
	}
	typed := voice
	typed.Voice, typed.VoiceContext = false, ""
	if _, err = f.h.SendInput(ctx, typed); err == nil {
		t.Fatal("request id of a voice input reused for typed input was admitted")
	}
}

func TestVoiceInputRejections(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create-local", "local")
	routed := f.create(t, "create-slack", "slack")
	f.slackRoute(t, routed)
	cases := []struct {
		name string
		req  host.InputRequest
		want error
	}{
		{"steer", host.InputRequest{ConversationID: local, Text: "hi", Mode: host.ModeSteer, Voice: true}, host.ErrInvalid},
		{"long context", host.InputRequest{ConversationID: local, Text: "hi", Voice: true, VoiceContext: strings.Repeat("é", host.MaxVoiceContextRunes+1)}, host.ErrInvalid},
		{"invalid UTF-8", host.InputRequest{ConversationID: local, Text: "hi", Voice: true, VoiceContext: "\xff"}, host.ErrInvalid},
		{"Slack root", host.InputRequest{ConversationID: routed, Text: "hi", Voice: true}, host.ErrUnsupported},
	}
	for i, c := range cases {
		c.req.RequestID = "reject-" + strconv.Itoa(i)
		if r, err := f.h.SendInput(ctx, c.req); !errors.Is(err, c.want) || r.WorkID != "" {
			t.Errorf("%s: %+v %v", c.name, r, err)
		}
	}
	// The bound counts characters, not bytes.
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "at-limit", ConversationID: local, Text: "hi", Voice: true, VoiceContext: strings.Repeat("é", host.MaxVoiceContextRunes)}); err != nil {
		t.Fatal(err)
	}
}
