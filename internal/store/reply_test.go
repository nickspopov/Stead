package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// An m: reply key names only agent prose of the same ordinary conversation:
// tool calls, tool results, owner rows, blank text, other conversations and
// the Resident (whose Activity is not its Chat) are not reply targets.
func TestInputReplyTargetAndQuotes(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("word ", 60)
	ids, err := s.AppendBatch(ctx, conv, []Message{
		{Role: "user", Text: "question", Source: Source{Kind: "owner", Via: "local"}},
		{Role: "assistant", Text: "The answer\nis here."},
		{Role: "assistant", Text: "calling", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"1"}`},
		{Role: "tool", Text: `{"stdout":"1"}`, ToolCallID: "c1", ToolName: "python_repl"},
		{Role: "assistant", Text: " \n\t "},
		{Role: "assistant", Text: long},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherIDs, err := s.AppendBatch(ctx, other, []Message{{Role: "assistant", Text: "elsewhere"}})
	if err != nil {
		t.Fatal(err)
	}
	key := func(id int64) string { return "m:" + strconv.FormatInt(id, 10) }
	got, err := s.InputReplyTarget(ctx, conv, key(ids[1]))
	if err != nil || got != (ReplyTarget{MessageID: ids[1], Text: "The answer\nis here.", Ordinary: true}) {
		t.Fatalf("target %+v %v", got, err)
	}
	for _, bad := range []string{key(ids[0]), key(ids[2]), key(ids[3]), key(ids[4]), key(otherIDs[0]), "m:0", "m:0" + strconv.FormatInt(ids[1], 10), "m:999999", "f:" + strconv.FormatInt(ids[1], 10), "a:1", ""} {
		if _, err := s.InputReplyTarget(ctx, conv, bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("key %q: %v", bad, err)
		}
	}
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	activity, err := s.AppendBatch(ctx, resident, []Message{{Role: "assistant", Text: "unpublished activity"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InputReplyTarget(ctx, resident, key(activity[0])); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resident activity is a target: %v", err)
	}
	if _, err := s.ResidentReplyTarget(ctx, resident, key(activity[0])); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resident m: key: %v", err)
	}
	if excerpt, cut := ExcerptCut(" a\n b ", 3); excerpt != "a b" || cut {
		t.Fatalf("uncut excerpt %q %v", excerpt, cut)
	}
	if excerpt, cut := ExcerptCut("a b c", 3); excerpt != "a b…" || !cut {
		t.Fatalf("cut excerpt %q %v", excerpt, cut)
	}
	if quotes, err := s.ReplyQuotes(ctx, resident, []string{key(activity[0])}); err != nil || len(quotes) != 0 {
		t.Fatalf("Resident quotes %v %v", quotes, err)
	}

	quotes, err := s.ReplyQuotes(ctx, conv, []string{key(ids[1]), key(ids[5]), key(ids[1]), key(ids[2])})
	if err != nil || len(quotes) != 3 {
		t.Fatalf("quotes %v %v", quotes, err)
	}
	if q := quotes[key(ids[1])]; q != (ResidentChatQuote{Key: key(ids[1]), Author: "agent", Text: "The answer is here."}) {
		t.Fatalf("quote %+v", q)
	}
	if q := quotes[key(ids[5])]; len([]rune(q.Text)) != QuoteRunes+1 || !strings.HasSuffix(q.Text, "…") {
		t.Fatalf("long quote %+v", q)
	}
	if q := quotes[key(ids[2])]; !q.Missing || q.Text != "" {
		t.Fatalf("tool call quote %+v", q)
	}

	// The model reads the resolved link with the owner row.
	if err = s.Append(ctx, conv, Message{Role: "user", Text: "why?", Source: Source{Kind: "owner", Via: "local", ReplyTo: key(ids[1])}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Messages(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	last := rows[len(rows)-1]
	if last.Reply == nil || *last.Reply != got || last.Text != "why?" {
		t.Fatalf("resolved %+v", last)
	}
	// recall.read shows the link on the reply and the original whole, however old.
	page, err := s.RecallRead(ctx, conv, last.ID, 0, 0, 0, 0, MaxRecallBytes)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Source == nil || page.Messages[0].Source.ReplyTo != key(ids[1]) {
		t.Fatalf("recall of the reply %+v %v", page, err)
	}
	page, err = s.RecallRead(ctx, conv, ids[5], 0, 0, 0, 0, MaxRecallBytes)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Content != long {
		t.Fatalf("recall of the original %+v %v", page, err)
	}
}
