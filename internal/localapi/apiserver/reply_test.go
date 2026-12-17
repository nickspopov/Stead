package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// In an ordinary conversation owner rows that reply to an agent message
// carry its quote in snapshots and history pages, also when the message is
// outside the page; input.submit admits m:<agent prose id> and refuses
// other keys with invalid_reply_to; info advertises input.reply_to.
func TestOrdinaryReplyQuotesAndSubmit(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	info, err := d.client.Info(ctx)
	if err != nil || !slices.Contains(info.Capabilities, "input.reply_to") {
		t.Fatalf("capabilities %v %v", info.Capabilities, err)
	}
	created, err := d.client.CreateConversation(ctx, "create-reply", localapi.CreateConversationPayload{Name: "reply", CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	conv := created.ConversationID
	db := d.host.Store
	ids, err := db.AppendBatch(ctx, conv, []store.Message{
		{Role: "user", Text: "question", Source: store.Source{Kind: "owner", Via: "local"}},
		{Role: "assistant", Text: "The answer\nis " + strings.Repeat("long ", 50)},
		{Role: "assistant", Text: "step", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"1"}`},
		{Role: "tool", Text: `{"stdout":"1"}`, ToolCallID: "c1", ToolName: "python_repl"},
	})
	if err != nil {
		t.Fatal(err)
	}
	key := func(id int64) string { return "m:" + strconv.FormatInt(id, 10) }
	for i := range 3 {
		if err = db.Append(ctx, conv, store.Message{Role: "assistant", Text: "filler " + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	replies, err := db.AppendBatch(ctx, conv, []store.Message{
		{Role: "user", Text: "why?", Source: store.Source{Kind: "owner", Via: "local", ReplyTo: key(ids[1])}},
		{Role: "user", Text: "gone?", Source: store.Source{Kind: "owner", Via: "local", ReplyTo: "m:999999"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]localapi.ChatQuote{
		replies[0]: {Key: key(ids[1]), Author: "agent", Text: store.Excerpt("The answer\nis "+strings.Repeat("long ", 50), store.QuoteRunes)},
		replies[1]: {Key: "m:999999", Author: "agent", Missing: true},
	}
	check := func(name string, rows []localapi.Row) {
		t.Helper()
		found := 0
		for _, r := range rows {
			q, ok := want[r.ID]
			switch {
			case ok && (r.Quote == nil || *r.Quote != q):
				t.Fatalf("%s row %d quote %+v, want %+v", name, r.ID, r.Quote, q)
			case ok:
				found++
			case r.Quote != nil:
				t.Fatalf("%s row %d has a quote %+v", name, r.ID, r.Quote)
			}
		}
		if found != len(want) {
			t.Fatalf("%s: %d of %d reply rows", name, found, len(want))
		}
	}
	snapshot, err := d.client.Snapshot(ctx, conv, 2)
	if err != nil {
		t.Fatal(err)
	}
	check("snapshot", snapshot.Rows)
	page, err := d.client.History(ctx, conv, replies[1]+1, 10)
	if err != nil {
		t.Fatal(err)
	}
	check("history", page.Rows)

	submit := func(request, replyTo string) (int, localapi.Error) {
		return post(t, d, fmt.Sprintf(`{"request_id":%q,"type":"input.submit","conversation_id":%q,"payload":{"text":"yes","mode":"follow_up","reply_to":%q}}`, request, conv, replyTo))
	}
	for i, target := range []string{key(ids[0]), key(ids[2]), "f:" + strconv.FormatInt(ids[1], 10), "m:999999"} {
		if status, apiErr := submit("bad-"+strconv.Itoa(i), target); status != http.StatusBadRequest || apiErr.Details["reason"] != localapi.ReasonInvalidReplyTo {
			t.Fatalf("reply_to %s: %d %+v", target, status, apiErr)
		}
	}
	if status, apiErr := submit("good", key(ids[1])); status >= 300 {
		t.Fatalf("reply to agent prose: %d %+v", status, apiErr)
	}
}
