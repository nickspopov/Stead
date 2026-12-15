package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func chatPage(t *testing.T, d *daemon, conv, query string) (int, localapi.ChatPage, []byte) {
	t.Helper()
	status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/chat"+query, "")
	var page localapi.ChatPage
	if status == http.StatusOK {
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&page); err != nil {
			t.Fatal(err)
		}
	}
	return status, page, body
}

func TestResidentChatRouteAndWatermark(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	db := d.host.Store
	id, err := db.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := func(auto bool, key string, source store.Source) (string, int64) {
		t.Helper()
		run, message, err := db.StartResidentRunMessage(ctx, id, store.Message{Role: "user", Text: "input from " + source.Kind, Source: source}, key, 1, auto)
		if err != nil {
			t.Fatal(err)
		}
		return run, message
	}
	finish := func(run, text string) {
		t.Helper()
		if err := db.FinishRun(ctx, run, "completed", &store.Message{Role: "assistant", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	run, local := start(true, "local:1", store.Source{Kind: "owner", Via: "local"})
	finish(run, "local answer")
	for _, key := range []string{"task:b1", "task:b2", "task:b3"} {
		beat, _ := start(true, key, store.Source{Kind: "job", Name: "pulse", JobKind: "heartbeat"})
		finish(beat, "")
	}
	run, slackInput := start(false, "slack:l:1", store.Source{Kind: "owner", Via: "slack", Relation: "owner"})
	finish(run, "draft never sent")
	job, _ := start(false, "task:job", store.Source{Kind: "job", Name: "later"})
	if _, _, err = db.RecordResidentAction(ctx, store.ResidentAction{ID: "act-1", RunID: job, Kind: "message", Text: "the result", TargetMessageID: slackInput}); err != nil {
		t.Fatal(err)
	}
	finish(job, "")

	status, page, body := chatPage(t, d, id, "")
	if status != http.StatusOK {
		t.Fatalf("chat %d %s", status, body)
	}
	var kinds []string
	for _, item := range page.Items {
		kinds = append(kinds, item.Key[:2]+item.Kind+"/"+item.Audience)
	}
	if got := strings.Join(kinds, " "); got != "m:input/local f:final/local m:input/slack a:message/slack" {
		t.Fatalf("items %s", got)
	}
	if bytes.Contains(body, []byte("slack:l:1")) || bytes.Contains(body, []byte("draft never sent")) || bytes.Contains(body, []byte("input from job")) {
		t.Fatalf("chat leaks keys, unsent text or host inputs: %s", body)
	}
	if item := page.Items[2]; item.Outcome != "replied" || item.Source == nil || item.Source.Via != "slack" {
		t.Fatalf("slack input %+v", item)
	}
	if item := page.Items[3]; item.ActionID != "act-1" || item.TargetMessageID != slackInput || item.RunID != job {
		t.Fatalf("delayed action %+v", item)
	}
	if page.Items[1].TargetMessageID != local || page.LocalReply.MessageID != page.Items[1].MessageID || page.LocalReply.ActionSeq != 0 {
		t.Fatalf("local final %+v mark %+v", page.Items[1], page.LocalReply)
	}

	var paged []string
	query := "?limit=1"
	for {
		status, older, body := chatPage(t, d, id, query)
		if status != http.StatusOK {
			t.Fatalf("page %d %s", status, body)
		}
		for i := len(older.Items) - 1; i >= 0; i-- {
			paged = append([]string{older.Items[i].Key}, paged...)
		}
		if !older.HasMore {
			break
		}
		query = "?limit=1&before=" + older.NextBefore
	}
	if len(paged) != 4 || paged[0] != page.Items[0].Key || paged[3] != page.Items[3].Key {
		t.Fatalf("paged %v", paged)
	}

	var list localapi.ConversationList
	ordinary, err := db.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, data := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations", "")
	if err = json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, c := range list.Conversations {
		switch c.ID {
		case id:
			seen++
			if c.Resident == nil || c.Resident.Mode != "on" || c.Resident.Epoch != 1 || c.Resident.LocalReply != page.LocalReply {
				t.Fatalf("resident in list %+v", c.Resident)
			}
		case ordinary:
			seen++
			if c.Resident != nil {
				t.Fatalf("ordinary marked Resident %+v", c.Resident)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("list %s", data)
	}

	status, _, body = chatPage(t, d, ordinary, "")
	var apiErr localapi.Error
	_ = json.Unmarshal(body, &apiErr)
	if status != http.StatusNotFound || apiErr.Details["reason"] != localapi.ReasonNotResident {
		t.Fatalf("ordinary chat %d %s", status, body)
	}
	for _, q := range []string{"?before=x", "?before=" + "MTox", "?limit=0"} {
		if status, _, body := chatPage(t, d, id, q); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", q, status, body)
		}
	}
	_, data = raw(t, d, http.MethodGet, "/v1/info", "")
	if !bytes.Contains(data, []byte(`"resident.chat"`)) {
		t.Fatalf("info %s", data)
	}
}

func TestResidentReplyFrame(t *testing.T) {
	frame, err := eventFrame(engine.Event{Seq: 9, Kind: engine.EventResidentReply, ConversationID: "c", RunID: "r",
		Reply: &engine.ResidentReply{Kind: "message", Audience: "local", ActionSeq: 3, ActionID: "resident/r/call/1", TargetMessageID: 7}}, "default", "i:9")
	if err != nil {
		t.Fatal(err)
	}
	var event localapi.Event
	if err = json.Unmarshal([]byte(strings.TrimSuffix(strings.SplitN(frame, "data: ", 2)[1], "\n\n")), &event); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(event.Payload))
	decoder.DisallowUnknownFields()
	var payload localapi.ResidentReplyPayload
	if err = decoder.Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if event.Kind != localapi.EventResidentReply || event.ConversationID != "c" || payload != (localapi.ResidentReplyPayload{RunID: "r", Kind: "message", Audience: "local", ActionSeq: 3, ActionID: "resident/r/call/1", TargetMessageID: 7}) {
		t.Fatalf("frame %s", frame)
	}
}
