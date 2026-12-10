package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type slackRequest struct {
	Method string
	Args   map[string]any
}

// fakeSlack records every Web API request (method + decoded JSON or form args) and answers
// from responses keyed by Slack method; unknown methods answer {"ok":true}.
type fakeSlack struct {
	mu        sync.Mutex
	requests  []slackRequest
	responses map[string]func(args map[string]any) string
}

func newFakeSlack(t *testing.T, responses map[string]func(map[string]any) string) (*fakeSlack, *httptest.Server) {
	t.Helper()
	f := &fakeSlack{responses: responses}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/")
		args := map[string]any{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			body, _ := io.ReadAll(r.Body)
			json.Unmarshal(body, &args)
		} else {
			r.ParseForm()
			for k := range r.Form {
				args[k] = r.Form.Get(k)
			}
		}
		f.mu.Lock()
		f.requests = append(f.requests, slackRequest{method, args})
		respond := f.responses[method]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if respond == nil {
			io.WriteString(w, `{"ok":true}`)
			return
		}
		io.WriteString(w, respond(args))
	}))
	t.Cleanup(server.Close)
	return f, server
}

func (f *fakeSlack) calls() []slackRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]slackRequest(nil), f.requests...)
}

func fixed(body string) func(map[string]any) string {
	return func(map[string]any) string { return body }
}

func call(t *testing.T, s *Service, method string, write bool, args string) map[string]any {
	t.Helper()
	out, err := s.Call(context.Background(), "conv-A", method, json.RawMessage(args), write)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	var result map[string]any
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func jsonOf(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

const listSchema = `{"ok":true,"items":[],"list":{"title":"Todos","list_metadata":{"schema":[
 {"id":"Col1","key":"title","name":"Title","type":"text","is_primary_column":true},
 {"id":"Col2","key":"todo_completed","name":"Completed","type":"todo_completed"},
 {"id":"Col3","key":"todo_assignee","name":"Assignee","type":"todo_assignee"},
 {"id":"Col4","key":"todo_due_date","name":"Due","type":"todo_due_date"},
 {"id":"Col5","key":"status","name":"Status","type":"select","options":{"choices":[{"value":"in_progress","label":"In Progress"}]}}]}}}`

func TestSlackMethodsMapToWebAPI(t *testing.T) {
	fake, server := newFakeSlack(t, map[string]func(map[string]any) string{
		"conversations.list":            fixed(`{"ok":true,"channels":[{"id":"C9","name":"general","num_members":3,"topic":{"value":"t"}}]}`),
		"users.conversations":           fixed(`{"ok":true,"channels":[{"id":"C1","name":"dev","is_private":true}]}`),
		"conversations.open":            fixed(`{"ok":true,"channel":{"id":"D7"}}`),
		"conversations.replies":         fixed(`{"ok":true,"messages":[{"ts":"1.1","user":"U1","text":"hi","files":[{"name":"a.txt"}],"reply_count":2},{"ts":"1.2","bot_id":"B1","username":"bot","text":"yo"}],"has_more":true,"response_metadata":{"next_cursor":"next"}}`),
		"conversations.history":         fixed(`{"ok":true,"messages":[{"ts":"2.1","user":"U1","text":"top"}]}`),
		"conversations.members":         fixed(`{"ok":true,"members":["U1","U2"]}`),
		"users.list":                    fixed(`{"ok":true,"members":[{"id":"U1","name":"sam","real_name":"Sam R","profile":{"display_name":"samr"}},{"id":"U2","name":"robot","is_bot":true}]}`),
		"users.info":                    fixed(`{"ok":true,"user":{"id":"U1","name":"sam","real_name":"Sam R","tz":"Europe/Helsinki","tz_offset":7200,"profile":{"display_name":"samr","title":"CTO"}}}`),
		"chat.getPermalink":             fixed(`{"ok":true,"permalink":"https://x.slack.com/archives/C1/p1"}`),
		"canvases.getContent":           fixed(`{"ok":true,"content":"# Plan"}`),
		"canvases.sections.lookup":      fixed(`{"ok":true,"sections":[{"id":"temp:C:1"}]}`),
		"canvases.create":               fixed(`{"ok":true,"canvas_id":"F1"}`),
		"conversations.canvases.create": fixed(`{"ok":true,"canvas_id":"F2"}`),
		"slackLists.items.list": func(args map[string]any) string {
			if args["include_list"] == true {
				return listSchema
			}
			return `{"ok":true,"items":[{"id":"Rec1","fields":[{"key":"title","text":"Buy milk","value":"[rich]"},{"key":"todo_completed","value":false}]}],"response_metadata":{"next_cursor":"c2"}}`
		},
		"slackLists.create":       fixed(`{"ok":true,"list_id":"F5","list_metadata":{"schema":[{"id":"Col1","key":"name","name":"Name","type":"text"}]}}`),
		"slackLists.items.create": fixed(`{"ok":true,"item":{"id":"Rec9"}}`),
		"chat.postMessage":        fixed(`{"ok":true,"ts":"900.1"}`),
	})
	s := newTestService(t, &testHandler{}, server.URL)
	richText := []any{map[string]any{"type": "rich_text", "elements": []any{map[string]any{"type": "rich_text_section", "elements": []any{map[string]any{"type": "text", "text": "Buy milk"}}}}}}
	cases := []struct {
		method string
		write  bool
		args   string
		want   []slackRequest // last requests made by the call, in order
		check  func(map[string]any) string
	}{
		{"slack.thread", false, `{"channel":"C1","ts":"1.1","limit":20}`, []slackRequest{{"conversations.replies", map[string]any{"channel": "C1", "ts": "1.1", "limit": "20"}}, {"users.info", map[string]any{"user": "U1"}}}, func(r map[string]any) string {
			return jsonOf(r["messages"]) + " " + jsonOf(r["next_cursor"])
		}},
		{"slack.history", false, `{"channel":"#general","oldest":"1.0"}`, []slackRequest{{"conversations.list", map[string]any{"types": "public_channel,private_channel", "exclude_archived": "true", "limit": "1000"}}, {"conversations.history", map[string]any{"channel": "C9", "limit": "50", "oldest": "1.0"}}}, nil},
		{"slack.channels", false, `{}`, []slackRequest{{"users.conversations", map[string]any{"types": "public_channel,private_channel", "exclude_archived": "true", "limit": "200"}}}, func(r map[string]any) string { return jsonOf(r["channels"]) }},
		{"slack.channels", false, `{"member_only":false,"types":"public","query":"gen"}`, []slackRequest{{"conversations.list", map[string]any{"types": "public_channel", "exclude_archived": "true", "limit": "200"}}}, func(r map[string]any) string { return jsonOf(r["channels"]) }},
		{"slack.members", false, `{"channel":"C1"}`, []slackRequest{{"conversations.members", map[string]any{"channel": "C1", "limit": "200"}}, {"users.list", map[string]any{"limit": "200"}}}, func(r map[string]any) string { return jsonOf(r["members"]) }},
		{"slack.users", false, `{"query":"SAMR"}`, nil, func(r map[string]any) string { return jsonOf(r["users"]) }},
		{"slack.user", false, `{"user":"U1"}`, []slackRequest{{"users.info", map[string]any{"user": "U1"}}}, func(r map[string]any) string { return jsonOf([]any{r["tz"], r["title"], r["display_name"]}) }},
		{"slack.permalink", false, `{"channel":"C1","ts":"1.1"}`, []slackRequest{{"chat.getPermalink", map[string]any{"channel": "C1", "message_ts": "1.1"}}}, func(r map[string]any) string { return jsonOf(r["permalink"]) }},
		{"slack.canvas_read", false, `{"canvas_id":"F1"}`, []slackRequest{{"canvases.getContent", map[string]any{"canvas_id": "F1", "content_type": "markdown"}}}, func(r map[string]any) string { return jsonOf([]any{r["markdown"], r["truncated"]}) }},
		{"slack.canvas_sections", false, `{"canvas_id":"F1","contains_text":"Plan","section_types":["h1"]}`, []slackRequest{{"canvases.sections.lookup", map[string]any{"canvas_id": "F1", "criteria": map[string]any{"contains_text": "Plan", "section_types": []any{"h1"}}}}}, func(r map[string]any) string { return jsonOf(r["section_ids"]) }},
		{"slack.list_items", false, `{"list_id":"F5","limit":10}`, []slackRequest{{"slackLists.items.list", map[string]any{"list_id": "F5", "limit": float64(10)}}}, func(r map[string]any) string { return jsonOf(r["items"]) + " " + jsonOf(r["next_cursor"]) }},
		{"slack.list_info", false, `{"list_id":"F5"}`, []slackRequest{{"slackLists.items.list", map[string]any{"list_id": "F5", "limit": float64(1), "include_list": true}}}, func(r map[string]any) string { return jsonOf(r["title"]) }},
		{"slack.edit", true, `{"channel":"C1","ts":"1.1","text":"**new**"}`, []slackRequest{{"chat.update", map[string]any{"channel": "C1", "ts": "1.1", "markdown_text": "**new**"}}}, nil},
		{"slack.delete", true, `{"channel":"C1","ts":"1.1"}`, []slackRequest{{"chat.delete", map[string]any{"channel": "C1", "ts": "1.1"}}}, nil},
		{"slack.react", true, `{"channel":"U3","ts":"1.1","emoji":":eyes:"}`, []slackRequest{{"conversations.open", map[string]any{"users": "U3"}}, {"reactions.add", map[string]any{"channel": "D7", "timestamp": "1.1", "name": "eyes"}}}, nil},
		{"slack.react", true, `{"channel":"C1","ts":"1.1","emoji":"eyes","remove":true}`, []slackRequest{{"reactions.remove", map[string]any{"channel": "C1", "timestamp": "1.1", "name": "eyes"}}}, nil},
		{"slack.canvas_create", true, `{"title":"T","markdown":"# Hi"}`, []slackRequest{{"canvases.create", map[string]any{"title": "T", "document_content": map[string]any{"type": "markdown", "markdown": "# Hi"}}}}, func(r map[string]any) string { return jsonOf(r["canvas_id"]) }},
		{"slack.canvas_create", true, `{"title":"T","markdown":"# Hi","channel":"C1"}`, []slackRequest{{"conversations.canvases.create", map[string]any{"channel_id": "C1", "title": "T", "document_content": map[string]any{"type": "markdown", "markdown": "# Hi"}}}}, func(r map[string]any) string { return jsonOf(r["canvas_id"]) }},
		{"slack.canvas_edit", true, `{"canvas_id":"F1","operation":"insert_after","section_id":"temp:C:1","markdown":"- [ ] x"}`, []slackRequest{{"canvases.edit", map[string]any{"canvas_id": "F1", "changes": []any{map[string]any{"operation": "insert_after", "section_id": "temp:C:1", "document_content": map[string]any{"type": "markdown", "markdown": "- [ ] x"}}}}}}, nil},
		{"slack.canvas_edit", true, `{"canvas_id":"F1","operation":"rename","title":"New"}`, []slackRequest{{"canvases.edit", map[string]any{"canvas_id": "F1", "changes": []any{map[string]any{"operation": "rename", "title_content": map[string]any{"type": "markdown", "markdown": "New"}}}}}}, nil},
		{"slack.canvas_share", true, `{"canvas_id":"F1","access":"write","channels":["#general"]}`, []slackRequest{{"conversations.list", map[string]any{"types": "public_channel,private_channel", "exclude_archived": "true", "limit": "1000"}}, {"canvases.access.set", map[string]any{"canvas_id": "F1", "access_level": "write", "channel_ids": []any{"C9"}}}}, nil},
		{"slack.canvas_delete", true, `{"canvas_id":"F1"}`, []slackRequest{{"canvases.delete", map[string]any{"canvas_id": "F1"}}}, nil},
		{"slack.list_create", true, `{"name":"Stead to-dos"}`, []slackRequest{{"slackLists.create", map[string]any{"name": "Stead to-dos", "todo_mode": true}}}, func(r map[string]any) string { return jsonOf(r) }},
		{"slack.list_add", true, `{"list_id":"F5","fields":{"title":"Buy milk"},"parent_item_id":"Rec1"}`, []slackRequest{{"slackLists.items.list", map[string]any{"list_id": "F5", "limit": float64(1), "include_list": true}}, {"slackLists.items.create", map[string]any{"list_id": "F5", "parent_item_id": "Rec1", "initial_fields": []any{map[string]any{"column_id": "Col1", "rich_text": richText}}}}}, func(r map[string]any) string { return jsonOf(r["item_id"]) }},
		{"slack.list_update", true, `{"list_id":"F5","item_id":"Rec1","fields":{"todo_completed":true}}`, []slackRequest{{"slackLists.items.list", map[string]any{"list_id": "F5", "limit": float64(1), "include_list": true}}, {"slackLists.items.update", map[string]any{"list_id": "F5", "cells": []any{map[string]any{"column_id": "Col2", "row_id": "Rec1", "checkbox": true}}}}}, nil},
		{"slack.list_delete_item", true, `{"list_id":"F5","item_id":"Rec1"}`, []slackRequest{{"slackLists.items.delete", map[string]any{"list_id": "F5", "id": "Rec1"}}}, nil},
		{"slack.list_share", true, `{"list_id":"F5","access":"read","users":["U1"]}`, []slackRequest{{"slackLists.access.set", map[string]any{"list_id": "F5", "access_level": "read", "user_ids": []any{"U1"}}}}, nil},
	}
	wantChecks := map[int]string{
		0:  `[{"bot":false,"files":["a.txt"],"reply_count":2,"text":"hi","ts":"1.1","user":"U1","user_name":"samr"},{"bot":true,"text":"yo","ts":"1.2","user_name":"bot"}] "next"`,
		2:  `[{"id":"C1","is_member":true,"is_private":true,"name":"dev"}]`,
		3:  `[{"id":"C9","is_member":false,"is_private":false,"name":"general","num_members":3,"topic":"t"}]`,
		4:  `[{"id":"U1","is_bot":false,"name":"sam","real_name":"Sam R"},{"id":"U2","is_bot":true,"name":"robot"}]`,
		5:  `[{"deleted":false,"display_name":"samr","id":"U1","is_bot":false,"name":"sam","real_name":"Sam R"}]`,
		6:  `["Europe/Helsinki","CTO","samr"]`,
		7:  `"https://x.slack.com/archives/C1/p1"`,
		8:  `["# Plan",false]`,
		9:  `["temp:C:1"]`,
		10: `[{"id":"Rec1","title":"Buy milk","todo_completed":false}] "c2"`,
		11: `"Todos"`,
		16: `"F1"`,
		17: `"F2"`,
		22: `{"columns":[{"id":"Col1","key":"name","name":"Name","type":"text"}],"list_id":"F5","truncated":false}`,
		23: `"Rec9"`,
	}
	for i, c := range cases {
		before := len(fake.calls())
		result := call(t, s, c.method, c.write, c.args)
		got := fake.calls()[before:]
		if c.want != nil && jsonOf(got) != jsonOf(c.want) {
			t.Errorf("case %d %s requests:\n got %s\nwant %s", i, c.method, jsonOf(got), jsonOf(c.want))
		}
		if c.check != nil {
			if g := c.check(result); g != wantChecks[i] {
				t.Errorf("case %d %s result:\n got %s\nwant %s", i, c.method, g, wantChecks[i])
			}
		}
	}
}

func TestSlackListCellsTyped(t *testing.T) {
	var schema struct {
		List listMeta `json:"list"`
	}
	if err := json.Unmarshal([]byte(listSchema), &schema); err != nil {
		t.Fatal(err)
	}
	got, err := cells(schema.List.ListMetadata.Schema, map[string]any{"todo_assignee": "U1", "Due": "2026-12-01", "status": "in progress", "todo_completed": false})
	if err != nil {
		t.Fatal(err)
	}
	byColumn := map[string]string{}
	for _, c := range got {
		byColumn[c["column_id"].(string)] = jsonOf(c)
	}
	want := map[string]string{
		"Col2": `{"checkbox":false,"column_id":"Col2"}`,
		"Col3": `{"column_id":"Col3","user":["U1"]}`,
		"Col4": `{"column_id":"Col4","date":["2026-12-01"]}`,
		"Col5": `{"column_id":"Col5","select":["in_progress"]}`,
	}
	if jsonOf(byColumn) != jsonOf(want) {
		t.Fatalf("cells %s", jsonOf(byColumn))
	}
	if _, err := cells(schema.List.ListMetadata.Schema, map[string]any{"nope": "x"}); err == nil || !strings.Contains(err.Error(), "unknown column") {
		t.Fatalf("unknown column: %v", err)
	}
	if _, err := cells(schema.List.ListMetadata.Schema, map[string]any{"todo_completed": "yes"}); err == nil {
		t.Fatal("string accepted for checkbox")
	}
}

// postFake answers chat.postMessage with increasing ts values and fails post number failAt (1-based; 0 never).
func postFake(t *testing.T, failAt int) (*fakeSlack, *Service) {
	t.Helper()
	n := 0
	fake, server := newFakeSlack(t, map[string]func(map[string]any) string{
		"chat.postMessage": func(map[string]any) string {
			n++
			if n == failAt {
				return `{"ok":false,"error":"msg_too_long"}`
			}
			return fmt.Sprintf(`{"ok":true,"ts":"900.%d"}`, n)
		},
		"chat.getPermalink": fixed(`{"ok":true,"permalink":"https://x.slack.com/archives/C1/p900"}`),
	})
	return fake, newTestService(t, &testHandler{}, server.URL)
}

func posts(fake *fakeSlack) []map[string]any {
	var out []map[string]any
	for _, r := range fake.calls() {
		if r.Method == "chat.postMessage" {
			out = append(out, r.Args)
		}
	}
	return out
}

func ownerReply(channel, thread string) inbound {
	return inbound{Kind: "message", EventID: "Ev-" + thread, Workspace: "TOWNER", User: "UOWNER", Channel: channel, TS: "950.1", Thread: thread, Text: "thanks", Direct: strings.HasPrefix(channel, "D")}
}

func assertResolves(t *testing.T, s *Service, e inbound) {
	t.Helper()
	got, err := s.resolve(context.Background(), e)
	if err != nil || got.Conversation != "conv-A" {
		t.Fatalf("owner reply in %s/%s resolved to %+v %v", e.Channel, e.Thread, got, err)
	}
}

var longMarkdown = strings.Repeat("para graph text.\n\n", 1300) // ~23k runes: needs several parts

func TestSlackPostBindsRouteToCallingConversation(t *testing.T) {
	fake, s := postFake(t, 0)
	result := call(t, s, "slack.post", true, jsonOf(map[string]any{"channel": "C1", "text": longMarkdown}))
	sent := posts(fake)
	if len(sent) < 2 || result["ts"] != "900.1" || result["thread"] != "900.1" || result["channel"] != "C1" || result["permalink"] != "https://x.slack.com/archives/C1/p900" || len(result["parts"].([]any)) != len(sent) {
		t.Fatalf("posts %d result %v", len(sent), result)
	}
	for i, args := range sent {
		if _, ok := args["text"]; ok || args["unfurl_links"] != false {
			t.Fatalf("post args %v", args)
		}
		if n := len([]rune(args["markdown_text"].(string))); n > 11000 {
			t.Fatalf("part has %d runes", n)
		}
		// Continuations are replies under the first part.
		if want := map[bool]any{true: nil, false: "900.1"}[i == 0]; args["thread_ts"] != want {
			t.Fatalf("part %d thread_ts %v", i, args["thread_ts"])
		}
	}
	r, err := s.ledger.byAlias(context.Background(), "TOWNER/C1/900.1")
	if err != nil || r.Conversation != "conv-A" {
		t.Fatalf("route %+v %v", r, err)
	}
	assertResolves(t, s, ownerReply("C1", "900.1")) // a reply under any continuation is in this thread

	// A reply posted into an existing thread keeps that thread and its existing alias.
	result = call(t, s, "slack.post", true, `{"channel":"C1","text":"again","thread_ts":"900.1","broadcast":true}`)
	last := posts(fake)[len(posts(fake))-1]
	if last["thread_ts"] != "900.1" || last["reply_broadcast"] != true || result["thread"] != "900.1" {
		t.Fatalf("thread post %v result %v", last, result)
	}
	where := call(t, s, "slack.whereami", false, `{}`)
	if jsonOf(where["routes"]) != `[{"channel":"C1","reply_only":true,"thread":"900.1"}]` {
		t.Fatalf("whereami %v", where)
	}
}

func TestWhereamiReportsDMRouteTopLevel(t *testing.T) {
	_, s := postFake(t, 0)
	r, err := s.resolve(context.Background(), event("Ev1", "100.1", "", "hi"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Call(context.Background(), r.Conversation, "slack.whereami", json.RawMessage(`{}`), false)
	if err != nil || string(out) != `{"routes":[{"channel":"D123"}],"truncated":false}` {
		t.Fatalf("whereami %s %v", out, err)
	}
}

func TestSlackPostDMBindsEveryPart(t *testing.T) {
	fake, s := postFake(t, 0)
	result := call(t, s, "slack.post", true, jsonOf(map[string]any{"channel": "D5", "text": longMarkdown, "thread_ts": "1.1"}))
	sent := posts(fake)
	if len(sent) < 2 {
		t.Fatalf("posts %d", len(sent))
	}
	for _, args := range sent {
		if args["thread_ts"] != nil {
			t.Fatalf("DM post threaded: %v", args)
		}
	}
	for i := range sent {
		assertResolves(t, s, ownerReply("D5", fmt.Sprintf("900.%d", i+1)))
	}
	if result["thread"] != "900.1" {
		t.Fatalf("result %v", result)
	}
}

func TestSlackPostBindsFirstPartBeforeLaterFailure(t *testing.T) {
	_, s := postFake(t, 2)
	_, err := s.Call(context.Background(), "conv-A", "slack.post", json.RawMessage(jsonOf(map[string]any{"channel": "C1", "text": longMarkdown})), true)
	if err == nil || !strings.Contains(err.Error(), "posted parts 900.1 in C1") || !strings.Contains(err.Error(), "msg_too_long") {
		t.Fatalf("partial failure: %v", err)
	}
	assertResolves(t, s, ownerReply("C1", "900.1"))
}

// bigSchema has 100 columns with 100 escapable choice labels each (~1 MiB encoded uncut).
func bigSchema() string {
	var choices []map[string]string
	for i := 0; i < 100; i++ {
		choices = append(choices, map[string]string{"value": fmt.Sprint(i), "label": strings.Repeat("<&>", 5)})
	}
	var schema []map[string]any
	for i := 0; i < 100; i++ {
		schema = append(schema, map[string]any{"id": fmt.Sprintf("Col%d", i), "key": fmt.Sprintf("k%d", i), "name": "N", "type": "select", "options": map[string]any{"choices": choices}})
	}
	return jsonOf(map[string]any{"ok": true, "items": []any{}, "list": map[string]any{"title": "T", "list_metadata": map[string]any{"schema": schema}}})
}

func TestSlackResultsFitHostBound(t *testing.T) {
	var msgs []string
	for i := 0; i < 100; i++ {
		msgs = append(msgs, fmt.Sprintf(`{"ts":"%d.1","bot_id":"B","text":%q}`, i, strings.Repeat("é", 6000)))
	}
	_, server := newFakeSlack(t, map[string]func(map[string]any) string{
		"conversations.history": fixed(`{"ok":true,"messages":[` + strings.Join(msgs, ",") + `],"response_metadata":{"next_cursor":"more"}}`),
		"canvases.getContent":   fixed(`{"ok":true,"content":"` + strings.Repeat("a&", 65000) + `"}`),
		"slackLists.items.list": fixed(bigSchema()),
	})
	s := newTestService(t, &testHandler{}, server.URL)
	for _, c := range []struct{ method, args string }{{"slack.history", `{"channel":"C1","limit":100}`}, {"slack.canvas_read", `{"canvas_id":"F1"}`}, {"slack.list_info", `{"list_id":"F5"}`}} {
		out, err := s.Call(context.Background(), "conv-A", c.method, json.RawMessage(c.args), false)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) >= 256*1024 {
			t.Fatalf("%s result %d bytes", c.method, len(out))
		}
		var r map[string]any
		json.Unmarshal(out, &r)
		if r["truncated"] != true || r["next_cursor"] != nil {
			t.Fatalf("%s truncated=%v next_cursor=%v", c.method, r["truncated"], r["next_cursor"])
		}
		if c.method == "slack.list_info" && r["columns"].([]any)[0].(map[string]any)["id"] != "Col0" {
			t.Fatalf("column IDs lost: %v", r["columns"])
		}
		if c.method == "slack.history" {
			first := r["messages"].([]any)[0].(map[string]any)["text"].(string)
			if len(first) > textBytes+len("…") {
				t.Fatalf("text not clipped: %d bytes", len(first))
			}
		}
	}
}

func TestSlackCallErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat.postMessage" {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{"ok":false,"error":"not_in_channel"}`)
	}))
	t.Cleanup(server.Close)
	s := newTestService(t, &testHandler{}, server.URL)
	ctx := context.Background()
	if _, err := s.Call(ctx, "c", "slack.post", json.RawMessage(`{"channel":"C1","text":"x"}`), true); err == nil || !strings.Contains(err.Error(), "ratelimited (retry_after=7s)") {
		t.Fatalf("ratelimit: %v", err)
	}
	_, err := s.Call(ctx, "c", "slack.history", json.RawMessage(`{"channel":"C1"}`), false)
	if err == nil || !strings.Contains(err.Error(), "conversations.history failed: not_in_channel") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("slack error: %v", err)
	}
	if _, err := s.Call(ctx, "c", "slack.post", json.RawMessage(`{"channel":"C1","text":"x"}`), false); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("write flag: %v", err)
	}
	if _, err := s.Call(ctx, "c", "slack.history", json.RawMessage(`{"chanel":"C1"}`), false); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown arg: %v", err)
	}
	if _, err := s.Call(ctx, "c", "slack.nope", nil, false); err == nil {
		t.Fatal("unknown method accepted")
	}
}
