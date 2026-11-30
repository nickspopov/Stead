package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nickspopov/stead/internal/tasks"
)

// slackWrites are the slack.* methods that change Slack; subagents may only read.
var slackWrites = map[string]bool{
	"slack.post": true, "slack.edit": true, "slack.delete": true, "slack.react": true,
	"slack.canvas_create": true, "slack.canvas_edit": true, "slack.canvas_share": true, "slack.canvas_delete": true,
	"slack.list_create": true, "slack.list_add": true, "slack.list_update": true, "slack.list_delete_item": true, "slack.list_share": true,
}

// Slack is engine.Slack. Local and Slack roots may read and write (a post from
// a local root binds a Slack route to it); children get read methods only.
func (h *Host) Slack(ctx context.Context, conversation, method string, args json.RawMessage) (json.RawMessage, error) {
	origin, err := h.Origin(ctx, conversation)
	if err != nil {
		return nil, err
	}
	if method == "slack.reply" {
		return h.slackReply(ctx, conversation, origin, args)
	}
	if h.SlackCall == nil {
		return nil, errors.New("Slack transport not configured")
	}
	write := slackWrites[method]
	if write && origin == OriginChild {
		return nil, fmt.Errorf("%s requires a root conversation; subagents may only read Slack", method)
	}
	return h.SlackCall(ctx, conversation, method, args, write)
}

// slackReply queues text for the conversation's own Slack thread through the
// proactive outbox, the same path as host deliveries. Like SendFile, a run that
// answers locally (owner input from a local client and work it started) may not
// reply in Slack.
func (h *Host) slackReply(ctx context.Context, conversation, origin string, raw json.RawMessage) (json.RawMessage, error) {
	destination, inRun := tasks.RunDestination(ctx, conversation)
	switch {
	case origin == OriginChild:
		return nil, errors.New("slack.reply requires a root conversation; subagents may only read Slack")
	case origin != OriginSlack:
		return nil, errors.New("slack.reply requires a Slack-bound conversation; use slack.post with a channel")
	case inRun && destination == "":
		return nil, errors.New("slack.reply: this run answers locally; put the result in your final answer, or use slack.post with channel and thread_ts if a Slack thread must see it")
	case h.SlackDeliver == nil:
		return nil, ErrTransportDisabled
	}
	var a struct {
		Text     string `json:"text"`
		DedupKey string `json:"dedup_key"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if err := h.SlackDeliver(ctx, conversation, a.Text, a.DedupKey); errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("slack.reply: no Slack thread is bound to this conversation yet")
	} else if err != nil {
		return nil, err
	}
	return json.RawMessage(`{"queued":true}`), nil
}
