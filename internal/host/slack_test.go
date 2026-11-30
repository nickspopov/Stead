package host_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/tasks"
)

func TestSlackCallsChildReadOnlyRootReadWrite(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create-local", "local")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	child, err := f.h.Tasks.Spawn(ctx, local, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"channel":"C1"}`)
	if _, err = f.h.Slack(ctx, local, "slack.history", args); err == nil || err.Error() != "Slack transport not configured" {
		t.Fatalf("unconfigured Slack: %v", err)
	}
	var calls []string
	f.h.SlackCall = func(_ context.Context, conversation, method string, raw json.RawMessage, write bool) (json.RawMessage, error) {
		calls = append(calls, conversation+" "+method+" "+string(raw)+" "+map[bool]string{true: "write", false: "read"}[write])
		return json.RawMessage(`{}`), nil
	}
	for _, c := range []struct{ conversation, method string }{
		{child.ID, "slack.history"}, {local, "slack.post"}, {routed, "slack.react"}, {routed, "slack.thread"},
	} {
		if _, err = f.h.Slack(ctx, c.conversation, c.method, args); err != nil {
			t.Fatalf("%s %s: %v", c.conversation, c.method, err)
		}
	}
	for _, method := range []string{"slack.post", "slack.edit", "slack.delete", "slack.react", "slack.canvas_create", "slack.canvas_edit", "slack.canvas_share", "slack.canvas_delete", "slack.list_create", "slack.list_add", "slack.list_update", "slack.list_delete_item", "slack.list_share"} {
		if _, err = f.h.Slack(ctx, child.ID, method, args); err == nil || !strings.Contains(err.Error(), "requires a root conversation") {
			t.Fatalf("child %s: %v", method, err)
		}
	}
	want := []string{
		child.ID + ` slack.history {"channel":"C1"} read`, local + ` slack.post {"channel":"C1"} write`,
		routed + ` slack.react {"channel":"C1"} write`, routed + ` slack.thread {"channel":"C1"} read`,
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls %v", calls)
	}
}

func TestSlackReplyQueuesForSlackRootsOnly(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	local := f.create(t, "create-local", "local")
	routed, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.slackRoute(t, routed)
	child, err := f.h.Tasks.Spawn(ctx, routed, "worker", "child task")
	if err != nil {
		t.Fatal(err)
	}
	f.h.SlackCall = func(context.Context, string, string, json.RawMessage, bool) (json.RawMessage, error) {
		t.Fatal("slack.reply must not use the synchronous Slack call")
		return nil, nil
	}
	var queued []string
	f.h.SlackDeliver = func(_ context.Context, conversation, text, key string) error {
		queued = append(queued, conversation+" "+text+" "+key)
		return nil
	}
	args := json.RawMessage(`{"text":"Review verdict: BLOCKING","dedup_key":"reply/run/call/abc"}`)
	if _, err = f.h.Slack(ctx, child.ID, "slack.reply", args); err == nil || !strings.Contains(err.Error(), "requires a root conversation") {
		t.Fatalf("child reply: %v", err)
	}
	if _, err = f.h.Slack(ctx, local, "slack.reply", args); err == nil || !strings.Contains(err.Error(), "Slack-bound conversation") {
		t.Fatalf("local reply: %v", err)
	}
	raw, err := f.h.Slack(ctx, routed, "slack.reply", args)
	if err != nil || string(raw) != `{"queued":true}` {
		t.Fatalf("routed reply: %s %v", raw, err)
	}
	if _, err = f.h.Slack(tasks.WithRunDestination(ctx, routed, ""), routed, "slack.reply", args); err == nil || !strings.Contains(err.Error(), "answers locally") {
		t.Fatalf("reply from a locally answered run: %v", err)
	}
	if _, err = f.h.Slack(tasks.WithRunDestination(ctx, routed, routed), routed, "slack.reply", args); err != nil {
		t.Fatalf("reply from a Slack-answered run: %v", err)
	}
	if want := []string{routed + " Review verdict: BLOCKING reply/run/call/abc", routed + " Review verdict: BLOCKING reply/run/call/abc"}; !reflect.DeepEqual(queued, want) {
		t.Fatalf("queued %v", queued)
	}
	f.h.SlackDeliver = func(context.Context, string, string, string) error { return sql.ErrNoRows }
	if _, err = f.h.Slack(ctx, routed, "slack.reply", args); err == nil || !strings.Contains(err.Error(), "no Slack thread is bound") {
		t.Fatalf("unbound reply: %v", err)
	}
}
