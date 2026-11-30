package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestSlackCapabilityArgumentShapes(t *testing.T) {
	cases := map[string][]string{
		"slack.whereami": {}, "slack.thread": {"channel", "ts", "limit", "cursor"},
		"slack.history":  {"channel", "limit", "oldest", "latest", "cursor"},
		"slack.channels": {"query", "member_only", "types", "limit"}, "slack.members": {"channel"},
		"slack.users": {"query"}, "slack.user": {"user"}, "slack.permalink": {"channel", "ts"},
		"slack.canvas_read": {"canvas_id"}, "slack.canvas_sections": {"canvas_id", "contains_text", "section_types"},
		"slack.list_items": {"list_id", "limit", "cursor"}, "slack.list_info": {"list_id"},
		"slack.reply": {"text"}, "slack.post": {"channel", "text", "thread_ts", "broadcast"}, "slack.edit": {"channel", "ts", "text"},
		"slack.delete": {"channel", "ts"}, "slack.react": {"channel", "ts", "emoji", "remove"},
		"slack.canvas_create": {"title", "markdown", "channel"},
		"slack.canvas_edit":   {"canvas_id", "operation", "markdown", "section_id", "title"},
		"slack.canvas_share":  {"canvas_id", "access", "channels", "users"}, "slack.canvas_delete": {"canvas_id"},
		"slack.list_create": {"name", "todo", "columns"}, "slack.list_add": {"list_id", "fields", "parent_item_id"},
		"slack.list_update": {"list_id", "item_id", "fields"}, "slack.list_delete_item": {"list_id", "item_id"},
		"slack.list_share": {"list_id", "access", "channels", "users"},
	}
	for name := range capabilityCatalog {
		if _, ok := cases[name]; strings.HasPrefix(name, "slack.") && !ok {
			t.Errorf("catalog method %s has no contract", name)
		}
	}
	for method, keys := range cases {
		item, ok := capabilityCatalog[method]
		if !ok || item.Description == "" {
			t.Errorf("undiscoverable method %s", method)
			continue
		}
		actual := []string{}
		for key, value := range item.Arguments {
			if value == "" {
				t.Errorf("%s: undocumented arg %s", method, key)
			}
			actual = append(actual, key)
		}
		sort.Strings(actual)
		sort.Strings(keys)
		if !reflect.DeepEqual(actual, keys) {
			t.Errorf("%s argument keys: got %v want %v", method, actual, keys)
		}
	}
}

func TestSlackCapabilitiesDispatchToSlackHook(t *testing.T) {
	e := taskEngine(t)
	ctx := context.Background()
	conversation, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.capability(ctx, conversation, "slack.whereami", json.RawMessage(`{}`)); err == nil || err.Error() != "Slack transport not configured" {
		t.Fatalf("unconfigured Slack: %v", err)
	}
	var got []string
	e.Slack = func(_ context.Context, id, method string, args json.RawMessage) (json.RawMessage, error) {
		got = append(got, id, method, string(args))
		return json.RawMessage(`{"ts":"1.2"}`), nil
	}
	raw := describedCall(t, e, conversation, "slack.post", map[string]any{"channel": "C1", "text": "hi"})
	if string(raw) != `{"ts":"1.2"}` || !reflect.DeepEqual(got, []string{conversation, "slack.post", `{"channel":"C1","text":"hi"}`}) {
		t.Fatalf("dispatch %s %v", raw, got)
	}
	if _, err = e.capability(ctx, conversation, "slack.upload", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unknown capability") || len(got) != 3 {
		t.Fatalf("unknown slack method reached Slack: %v %v", err, got)
	}
}

func TestSlackReplyAddsPerCellDedupKey(t *testing.T) {
	e := taskEngine(t)
	conversation, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	e.Slack = func(_ context.Context, id, method string, args json.RawMessage) (json.RawMessage, error) {
		var a struct {
			Text     string `json:"text"`
			DedupKey string `json:"dedup_key"`
		}
		if err := json.Unmarshal(args, &a); err != nil || method != "slack.reply" || id != conversation {
			t.Fatalf("dispatch %s %s %s %v", id, method, args, err)
		}
		keys = append(keys, a.DedupKey)
		return json.RawMessage(`{"queued":true}`), nil
	}
	reply := func(call, text string) {
		ctx := context.WithValue(context.Background(), artifactCellKey{}, artifactCell{toolCallID: call, runID: "run-1"})
		if _, err := e.capability(ctx, conversation, "slack.reply", json.RawMessage(`{"text":"`+text+`","dedup_key":"forged"}`)); err == nil {
			t.Fatal("model-supplied dedup_key accepted")
		}
		if _, err := e.capability(ctx, conversation, "slack.reply", json.RawMessage(`{"text":"`+text+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	reply("call-1", "done")
	reply("call-1", "done")
	reply("call-1", "other")
	reply("call-2", "done")
	if keys[0] != keys[1] || keys[0] == keys[2] || keys[0] == keys[3] || !strings.HasPrefix(keys[0], "reply/run-1/call-1/") {
		t.Fatalf("dedup keys %v", keys)
	}
	if _, err = e.capability(context.Background(), conversation, "slack.reply", json.RawMessage(`{"text":" "}`)); err == nil {
		t.Fatal("empty reply accepted")
	}
}
