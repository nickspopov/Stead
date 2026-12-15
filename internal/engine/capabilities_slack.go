package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// slack.* calls go to Engine.Slack; the host refuses write methods for subagents.
func init() {
	channel := "Slack channel: ID (C…, G…, D…), #name, or user ID (U…) for the DM with that user"
	registerCapabilities(
		Capability{"slack.whereami", "List the current conversation's Slack routes [{channel, channel_name, thread, reply_only}]; empty when the conversation is not Slack-routed. A route without thread is top-level (DMs are always top-level); reply_only routes only receive owner replies to slack.post messages.", map[string]string{}},
		Capability{"slack.thread", "Read messages of a Slack thread: {ts, user, user_name, bot, text, files, reply_count}; text clipped to 4000 bytes, reports truncated and next_cursor; a result cut by the size bound has no next_cursor, so retry with a smaller limit.", map[string]string{"channel": channel + " required", "ts": "thread root message ts required", "limit": "optional max messages, default 100", "cursor": "optional next_cursor from a previous call"}},
		Capability{"slack.history", "Read top-level messages of a Slack channel, newest first, same message shape as slack.thread.", map[string]string{"channel": channel + " required", "limit": "optional max messages, default 50", "oldest": "optional lower ts bound", "latest": "optional upper ts bound", "cursor": "optional next_cursor from a previous call"}},
		Capability{"slack.channels", "List Slack channels: {id, name, is_private, is_member, topic, purpose, num_members}.", map[string]string{"query": "optional name filter", "member_only": "optional bool, default true: only channels Stead is a member of", "types": "optional comma list of public, private; default public,private", "limit": "optional max channels, default 200"}},
		Capability{"slack.members", "List members of a Slack channel: [{id, name, real_name, is_bot}].", map[string]string{"channel": channel + " required"}},
		Capability{"slack.users", "Search Slack workspace users by name, real name or display name (directory cached 10 min): {id, name, real_name, display_name, is_bot, deleted}.", map[string]string{"query": "optional search text; empty lists users"}},
		Capability{"slack.user", "Read one Slack user's profile subset, including timezone.", map[string]string{"user": "Slack user ID (U…) required"}},
		Capability{"slack.permalink", "Return the permalink of a Slack message.", map[string]string{"channel": channel + " required", "ts": "message ts required"}},
		Capability{"slack.canvas_read", "Read a Slack canvas as Markdown, clipped, with truncated flag.", map[string]string{"canvas_id": "canvas ID (F…) required"}},
		Capability{"slack.canvas_sections", "Find section IDs in a Slack canvas for slack.canvas_edit.", map[string]string{"canvas_id": "canvas ID (F…) required", "contains_text": "optional text the section contains", "section_types": "optional list of section types such as any_header, h1, h2, h3, list, table"}},
		Capability{"slack.list_items", "Read items of a Slack List; each item is {id, column_key: plain value}.", map[string]string{"list_id": "Slack List ID required", "limit": "optional max items, default 100", "cursor": "optional next_cursor from a previous call"}},
		Capability{"slack.list_info", "Read a Slack List's metadata and columns (keys, names, types, select options).", map[string]string{"list_id": "Slack List ID required"}},
		Capability{"slack.reply", "Queue a Markdown reply in this conversation's own Slack thread (Slack-bound root conversations only; refused in runs that answer locally); returns {queued: true}. Host-event turns reach Slack only this way; an owner Slack turn's final answer is posted without it. Write @name only to notify a real login.", map[string]string{"text": "standard Markdown required; long text is split into several messages"}},
		Capability{"slack.post", "Post a Markdown message to Slack as Stead (root conversations only); returns {channel, ts, thread, permalink}. Owner replies in that thread wake this conversation. Post first only when the owner asks or the task requires it. Write @name only to notify a real login.", map[string]string{"channel": channel + " required", "text": "standard Markdown required; long text is split into several messages", "thread_ts": "optional thread to reply in", "broadcast": "optional bool, default false: also show a thread reply in the channel"}},
		Capability{"slack.edit", "Replace the text of one of Stead's own Slack messages (root conversations only).", map[string]string{"channel": channel + " required", "ts": "message ts required", "text": "new Markdown text required"}},
		Capability{"slack.delete", "Delete one of Stead's own Slack messages (root conversations only).", map[string]string{"channel": channel + " required", "ts": "message ts required"}},
		Capability{"slack.react", "Add or remove an emoji reaction on a Slack message (root conversations only).", map[string]string{"channel": channel + " required", "ts": "message ts required", "emoji": "emoji name without colons required", "remove": "optional bool, default false"}},
		Capability{"slack.canvas_create", "Create a Slack canvas from Markdown (root conversations only); with channel creates that channel's canvas. Returns {canvas_id}.", map[string]string{"title": "canvas title required", "markdown": "canvas content in Markdown required", "channel": "optional " + channel}},
		Capability{"slack.canvas_edit", "Apply one change to a Slack canvas (root conversations only).", map[string]string{"canvas_id": "canvas ID (F…) required", "operation": "insert_at_start, insert_at_end, insert_before, insert_after, replace, delete or rename required", "markdown": "Markdown content for insert and replace", "section_id": "section from slack.canvas_sections for insert_before, insert_after, delete and optional for replace", "title": "new title for rename"}},
		Capability{"slack.canvas_share", "Share a Slack canvas with channels or users (root conversations only).", map[string]string{"canvas_id": "canvas ID (F…) required", "access": "read or write required", "channels": "list of channel IDs, or users; not both", "users": "list of user IDs, or channels; not both"}},
		Capability{"slack.canvas_delete", "Delete a Slack canvas (root conversations only).", map[string]string{"canvas_id": "canvas ID (F…) required"}},
		Capability{"slack.list_create", "Create a Slack List (root conversations only; paid plans); returns {list_id, columns}.", map[string]string{"name": "list name required", "todo": "optional bool, default true: to-do list with completion, assignee and due date columns", "columns": "optional list of column definitions {key, name, type, options}"}},
		Capability{"slack.list_add", "Add an item to a Slack List (root conversations only); returns the item ID.", map[string]string{"list_id": "Slack List ID required", "fields": "object {column_key: value} required; text, user IDs, date YYYY-MM-DD, checkbox bool or select option", "parent_item_id": "optional parent item for a subtask"}},
		Capability{"slack.list_update", "Update fields of a Slack List item (root conversations only).", map[string]string{"list_id": "Slack List ID required", "item_id": "item ID required", "fields": "object {column_key: value} required, same values as slack.list_add"}},
		Capability{"slack.list_delete_item", "Delete an item from a Slack List (root conversations only).", map[string]string{"list_id": "Slack List ID required", "item_id": "item ID required"}},
		Capability{"slack.list_share", "Share a Slack List with channels or users (root conversations only).", map[string]string{"list_id": "Slack List ID required", "access": "read or write required", "channels": "list of channel IDs, or users; not both", "users": "list of user IDs, or channels; not both"}},
	)
}

// slackReplyArgs adds the outbox dedup key: one reply text per Python cell is
// queued once, even if the host repeats the call.
func slackReplyArgs(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Text string `json:"text"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	if strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("slack.reply requires text")
	}
	cell, ok := ctx.Value(artifactCellKey{}).(artifactCell)
	if !ok {
		return nil, errors.New("slack.reply requires an active Python cell")
	}
	sum := sha256.Sum256([]byte(a.Text))
	return json.Marshal(map[string]string{"text": a.Text, "dedup_key": "reply/" + cell.runID + "/" + cell.toolCallID + "/" + hex.EncodeToString(sum[:8])})
}
