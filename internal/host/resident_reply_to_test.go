package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// An owner reply to an agent message reaches the model as the owner's words
// followed by a host note quoting that message, a final by [mN] and an
// explicit message by its action ID; the stored row keeps only the words.
func TestResidentReplyToReachesModelAsHostNote(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report := "Report: " + strings.Repeat("all good. ", 40)
	var mu sync.Mutex
	var requests []provider.Request
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		mu.Lock()
		requests = append(requests, r)
		mu.Unlock()
		switch text := lastUser(r); {
		case r.Messages[len(r.Messages)-1].Role == "tool":
			return provider.Result{}, nil
		case strings.HasPrefix(text, "hello"):
			return provider.Result{Text: "Two meetings today."}, nil
		case strings.HasPrefix(text, "report"):
			code, _ := json.Marshal(map[string]string{"code": "stead.resident.reply(" + strconv.Quote(report) + ")"})
			return provider.Result{ToolCalls: []provider.ToolCall{{ID: "reply", Name: "python_repl", Arguments: code}}}, nil
		}
		return provider.Result{}, nil
	}}, python)
	f.withContext(t)
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	request := func(text string) string { return strings.Trim(strings.ReplaceAll(text, " ", "-"), "?") }
	send := func(text, replyTo string) (host.Receipt, error) {
		return f.h.SendInput(ctx, host.InputRequest{RequestID: request(text), ConversationID: id, Text: text, ResidentEpoch: state.Epoch, ReplyTo: replyTo})
	}
	for _, text := range []string{"hello", "report please"} {
		if _, err = send(text, ""); err != nil {
			t.Fatal(err)
		}
		waitWork(t, f.h, request(text), "completed")
	}
	entries, _, _, err := f.e.Store.ResidentChat(ctx, id, store.ResidentChatCursor{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	var final, action string
	var finalID int64
	var actionID string
	for _, e := range entries {
		switch e.Kind {
		case "final":
			final, finalID = "f:"+strconv.FormatInt(e.MessageID, 10), e.MessageID
		case "message":
			action, actionID = "a:"+strconv.FormatInt(e.ActionSeq, 10), e.ActionID
		}
	}
	if final == "" || action == "" {
		t.Fatalf("chat %+v", entries)
	}
	for i, target := range []string{"m:" + strconv.FormatInt(entries[0].MessageID, 10), "f:999999", "a:x", strings.Replace(action, ":", ":0", 1), ""} {
		req := host.InputRequest{RequestID: "bad-" + strconv.Itoa(i), ConversationID: id, Text: "x", ResidentEpoch: state.Epoch, ReplyTo: target}
		if target == "" {
			req.Voice, req.ReplyTo = true, final
		}
		if _, err := f.h.SendInput(ctx, req); !errors.Is(err, host.ErrInvalidReplyTo) {
			t.Fatalf("reply_to %q: %v", req.ReplyTo, err)
		}
	}
	notes := map[string]string{
		final:  "[host reply-to] The owner is replying to your earlier message [m" + strconv.FormatInt(finalID, 10) + "]: \"Two meetings today.\"",
		action: "[host reply-to] The owner is replying to your earlier resident.reply message (action " + actionID + ", not a message ID): " + strconv.Quote(string([]rune(strings.TrimSpace(report))[:300])+"…") + "; full text: resident.action(" + strconv.Quote(actionID) + ")",
	}
	for text, target := range map[string]string{"about the meetings": final, "and the backups?": action} {
		first, err := send(text, target)
		if err != nil {
			t.Fatal(err)
		}
		waitWork(t, f.h, request(text), "completed")
		if again, err := send(text, target); err != nil || !again.Duplicate || again.WorkID != first.WorkID {
			t.Fatalf("retry %+v %v", again, err)
		}
		other := final
		if target == final {
			other = action
		}
		if _, err = send(text, other); err == nil {
			t.Fatal("request id reused with another reply_to was admitted")
		}
		spelled := host.InputRequest{RequestID: request(text), ConversationID: id, Text: text, ResidentEpoch: state.Epoch, AttachmentIDs: []string{"reply_to", target}}
		if _, err = f.h.SendInput(ctx, spelled); !errors.Is(err, host.ErrInvalid) {
			t.Fatalf("attachments spelling the reply link: %v", err)
		}
		mu.Lock()
		var seen string
		for _, r := range requests {
			if user := lastUser(r); strings.HasPrefix(user, text) {
				seen = user
			}
		}
		mu.Unlock()
		if !strings.HasSuffix(seen, "\n\n"+notes[target]) || strings.Count(seen, "[host reply-to]") != 1 {
			t.Fatalf("model input %q\nwant note %q", seen, notes[target])
		}
	}
	rows, err := f.e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rows {
		if m.Source.ReplyTo != "" && (strings.Contains(m.Text, "host reply-to") || strings.Contains(m.Text, "Two meetings") || strings.Contains(m.Text, "all good")) {
			t.Fatalf("quoted text stored as the owner's: %q", m.Text)
		}
	}
}
