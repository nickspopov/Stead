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
)

// replyKeys returns the m: key of the first assistant prose row with text in
// conversation, and the m: key of its first user row.
func replyKeys(t *testing.T, f *fixture, conversation, text string) (agent, owner string) {
	t.Helper()
	rows, err := f.e.Store.Messages(context.Background(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rows {
		switch {
		case m.Role == "assistant" && m.ToolCallID == "" && m.Text == text && agent == "":
			agent = "m:" + strconv.FormatInt(m.ID, 10)
		case m.Role == "user" && owner == "":
			owner = "m:" + strconv.FormatInt(m.ID, 10)
		}
	}
	if agent == "" || owner == "" {
		t.Fatalf("no %q in %+v", text, rows)
	}
	return agent, owner
}

// In an ordinary chat an owner input replies to an agent message by m:<id>:
// the model sees the owner's words and one host note quoting it; the row
// keeps only the words; keys of other kinds or rows are refused.
func TestOrdinaryReplyToReachesModelAsHostNote(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var seen []string
	f := newFixture(t, &scripted{answer: func(r provider.Request) (provider.Result, error) {
		text := lastUser(r)
		mu.Lock()
		seen = append(seen, text)
		mu.Unlock()
		if text == "hello" {
			return provider.Result{Text: "Two meetings\ntoday."}, nil
		}
		return provider.Result{Text: "noted"}, nil
	}}, "")
	conversation := f.create(t, "create", "reply")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i1", "completed")
	agent, owner := replyKeys(t, f, conversation, "Two meetings\ntoday.")
	for i, target := range []string{owner, "f:" + strings.TrimPrefix(agent, "m:"), "a:1", "m:999999", strings.Replace(agent, ":", ":0", 1), ""} {
		req := host.InputRequest{RequestID: "bad-" + strconv.Itoa(i), ConversationID: conversation, Text: "x", ReplyTo: target}
		if target == "" {
			req.Voice, req.ReplyTo = true, agent
		}
		if _, err := f.h.SendInput(ctx, req); !errors.Is(err, host.ErrInvalidReplyTo) {
			t.Fatalf("reply_to %q: %v", req.ReplyTo, err)
		}
	}
	other := f.create(t, "create-other", "other")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "cross", ConversationID: other, Text: "x", ReplyTo: agent}); !errors.Is(err, host.ErrInvalidReplyTo) {
		t.Fatalf("another conversation's message: %v", err)
	}
	first, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "about them", ReplyTo: agent})
	if err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i2", "completed")
	if again, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "about them", ReplyTo: agent}); err != nil || !again.Duplicate || again.WorkID != first.WorkID {
		t.Fatalf("retry %+v %v", again, err)
	}
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "about them"}); err == nil {
		t.Fatal("request id reused without the reply link was admitted")
	}
	note := "\n\n[host reply-to] The owner is replying to your earlier message [m" + strings.TrimPrefix(agent, "m:") + "]: \"Two meetings today.\""
	mu.Lock()
	last := seen[len(seen)-1]
	mu.Unlock()
	if last != "about them"+note {
		t.Fatalf("model input %q", last)
	}
	rows, err := f.e.Store.Messages(ctx, conversation)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rows {
		if m.Source.ReplyTo != "" && m.Text != "about them" {
			t.Fatalf("stored reply row %q", m.Text)
		}
	}
}

// A steered reply joins the active run and carries its note; in a
// Slack-routed root it is admitted as follow_up and its answer stays local.
func TestOrdinaryReplyToSteerAndSlackRoot(t *testing.T) {
	python := os.Getenv("STEAD_TEST_PYTHON")
	if python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	steered := make(chan string, 1)
	p := &scripted{release: make(chan struct{}), started: make(chan string, 8)}
	p.answer = func(r provider.Request) (provider.Result, error) {
		if lastUser(r) == "hello" {
			return provider.Result{Text: "Ready."}, nil
		}
		for _, m := range r.Messages {
			if m.Role == "user" && strings.HasPrefix(m.Text, "also this") {
				select {
				case steered <- m.Text:
				default:
				}
				return provider.Result{Text: "both done"}, nil
			}
		}
		if strings.HasPrefix(lastUser(r), "block:") {
			return provider.Result{ToolCalls: []provider.ToolCall{{ID: "cell", Name: "python_repl", Arguments: json.RawMessage(`{"code":"print(1)"}`)}}}, nil
		}
		return provider.Result{Text: "answer to " + lastUser(r)}, nil
	}
	f := newFixture(t, p, python)
	conversation := f.create(t, "create", "steer")
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i0", ConversationID: conversation, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "i0", "completed")
	agent, _ := replyKeys(t, f, conversation, "Ready.")
	for text := range p.started {
		if text == "hello" {
			break
		}
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i1", ConversationID: conversation, Text: "block: start"}); err != nil {
		t.Fatal(err)
	}
	for text := <-p.started; text != "block: start"; text = <-p.started {
	}
	if _, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "i2", ConversationID: conversation, Text: "also this", Mode: host.ModeSteer, ReplyTo: agent}); err != nil {
		t.Fatal(err)
	}
	close(p.release)
	waitWork(t, f.h, "i1", "completed")
	waitWork(t, f.h, "i2", "completed")
	want := "also this\n\n[host reply-to] The owner is replying to your earlier message [m" + strings.TrimPrefix(agent, "m:") + "]: \"Ready.\""
	select {
	case got := <-steered:
		if got != want {
			t.Fatalf("steered model input %q\nwant %q", got, want)
		}
	default:
		t.Fatal("the steered reply never reached the model")
	}
	if runs, err := f.e.Store.RecentRuns(ctx, conversation, 10); err != nil || len(runs) != 2 {
		t.Fatalf("the steered reply must join the active run: %+v %v", runs, err)
	}

	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	if _, err = f.h.SendInput(ctx, host.InputRequest{RequestID: "s1", ConversationID: routed, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	waitWork(t, f.h, "s1", "completed")
	routedAgent, _ := replyKeys(t, f, routed, "Ready.")
	r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: "s2", ConversationID: routed, Text: "and then?", Mode: host.ModeSteer, ReplyTo: routedAgent})
	if err != nil {
		t.Fatal(err)
	}
	if r.Mode != host.ModeFollowUp {
		t.Fatalf("Slack root reply admitted as %q", r.Mode)
	}
	waitWork(t, f.h, "s2", "completed")
	if f.slack.count() != 0 {
		t.Fatalf("local reply reached Slack: %v", f.slack.sent)
	}
	rows, err := f.e.Store.Messages(ctx, routed)
	if err != nil || !strings.HasSuffix(rows[len(rows)-1].Text, "[host reply-to] The owner is replying to your earlier message [m"+strings.TrimPrefix(routedAgent, "m:")+"]: \"Ready.\"") {
		t.Fatalf("routed answer to the reply %+v %v", rows[len(rows)-1], err)
	}
}
