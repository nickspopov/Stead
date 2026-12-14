package agentimport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

const historyManifestV2 = `{"schema_version":2,"message_format":"pi-session-entry-jsonl","provider_stack":"pi-ai","created_at":"2025-03-01T09:00:00Z"}`

func writeHistoryConversation(t *testing.T, base, key, record, manifest string, rows ...string) {
	t.Helper()
	dir := filepath.Join(base, "conversations", base64.RawURLEncoding.EncodeToString([]byte(key)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"conversation.json": record, "manifest.json": manifest}
	if len(rows) > 0 {
		files["messages.jsonl"] = strings.Join(rows, "\n") + "\n"
	}
	for name, content := range files {
		if content == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func historyRow(t *testing.T, id string, message map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"type": "message", "id": id, "parentId": nil, "timestamp": "2025-03-01T00:00:00Z", "message": message})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func historyAt(s string) map[string]any { return map[string]any{"created_at": s} }

func historyNS(t *testing.T, s string) int64 {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return at.UnixNano()
}

func TestReadHistory(t *testing.T) {
	base := t.TempDir()
	call := func(id, name string, args map[string]any) map[string]any {
		return map[string]any{"type": "toolCall", "id": id, "name": name, "arguments": args}
	}
	send := func(id, name, text string) map[string]any {
		return call(id, name, map[string]any{"channel": "slack", "action": "send", "chat_id": "C1", "message": text})
	}
	result := func(id, callID, text string, isError bool) map[string]any {
		return map[string]any{"id": id, "role": "toolResult", "toolCallId": callID, "toolName": "x", "isError": isError,
			"content": []any{map[string]any{"type": "text", "text": text}}, "metadata": historyAt("2025-03-01T10:00:06Z")}
	}
	notification := `<channel-notification source="slack" chat_id="C1" sender_id="U7" sender_name="Sam &amp; Co" message_id="9.1">` + "\n" +
		`<thread-context><thread-starter sender_id="U8">quoted</thread-starter></thread-context>` + "\n" +
		`<attachment kind="file" local_path="/tmp/x.pdf" />` + "\n" +
		`<attachment kind="audio"><attempted_transcription>Book A &amp; B</attempted_transcription><attempted_transcription_error>omit</attempted_transcription_error></attachment>` + "\n" +
		`ping <mention id="U1">@Agent</mention> &lt;now&gt;` + "\n</channel-notification>"

	writeHistoryConversation(t, base, "default:agent-a", `{"id":"default","agent_id":"agent-a"}`, historyManifestV2,
		`{"type":"session","version":3,"id":"default","timestamp":"2025-03-01T09:00:00Z","cwd":"/x"}`,
		historyRow(t, "e1", map[string]any{"id": "m1", "role": "user", "content": "Check the deploy.\n<system-reminder>internal</system-reminder>", "timestamp": 0, "metadata": historyAt("2025-03-01T10:00:00Z")}),
		historyRow(t, "e2", map[string]any{"id": "m2", "role": "user", "content": "<system-reminder>only</system-reminder>", "metadata": historyAt("2025-03-01T10:00:01Z")}),
		historyRow(t, "e3", map[string]any{"id": "m3", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Draft"}}, "metadata": historyAt("2025-03-01T10:00:05Z")}),
		historyRow(t, "e4", map[string]any{"id": "m3", "role": "assistant", "metadata": historyAt("2025-03-01T10:00:05Z"), "content": []any{
			map[string]any{"type": "thinking", "thinking": "secret plan"},
			map[string]any{"type": "text", "text": "Pushing now."},
			call("c1", "Bash", map[string]any{"command": "git push origin main", "description": "Push"}),
			call("c2", "Bash", map[string]any{"command": "cat ~/.ssh/id_rsa"}),
			send("c3", "MessageChannel", "Deployed."),
			send("c4", "message_channel", "Second note."),
			send("c5", "MessageChannel", "Retry note."),
			call("c6", "MessageChannel", map[string]any{"channel": "slack", "action": "react", "emoji": "eyes"}),
		}}),
		historyRow(t, "e5", result("m4", "c1", "Everything up-to-date", false)),
		historyRow(t, "e6", result("m5", "c2", "Tool execution denied.", true)),
		historyRow(t, "e7", result("m6", "c3", "Message sent to slack (message_id: 1.2)", false)),
		historyRow(t, "e8", result("m7", "c5", `Error: Channel "slack" is not currently running.`, false)),
		historyRow(t, "e9", result("m8", "c6", "Reacted", false)),
		`{"type":"compaction","id":"e10","parentId":"e9","timestamp":"2025-03-01T10:00:07Z","summary":"old","firstKeptEntryId":null,"tokensBefore":1,"message":{"id":"m9","role":"user","content":"summary"}}`,
		historyRow(t, "e11", map[string]any{"id": "m10", "role": "user", "timestamp": historyNS(t, "2025-03-01T09:59:00Z") / 1e6, "content": []any{
			map[string]any{"type": "text", "text": notification},
			map[string]any{"type": "image", "mimeType": "image/png", "data": "iVBORw0KGgo="},
		}}),
		`{not json`,
		`{"type":"label","id":"e12","parentId":"e11","timestamp":"2025-03-01T10:01:00Z"}`,
		historyRow(t, "e13", map[string]any{"id": "m11", "role": "assistant", "metadata": historyAt("2026-01-01T00:00:00Z"), "content": []any{
			map[string]any{"type": "redacted", "data": "x"}, map[string]any{"type": "text", "text": "Done."},
		}}),
	)
	writeHistoryConversation(t, base, "conversation:local-conv-2", `{"id":"local-conv-2","agent_id":"agent-a","summary":"Release\nplan","hidden":false}`, historyManifestV2,
		historyRow(t, "e1", map[string]any{"id": "m1", "role": "user", "content": "Plan it.", "metadata": historyAt("2025-02-01T08:00:00Z")}),
		historyRow(t, "e2", map[string]any{"id": "m2", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Planned."}}, "metadata": historyAt("2025-02-01T08:00:01Z")}),
	)
	userRow := historyRow(t, "e1", map[string]any{"id": "m1", "role": "user", "content": "hi", "metadata": historyAt("2025-01-01T00:00:00Z")})
	writeHistoryConversation(t, base, "conversation:hidden", `{"id":"hidden","agent_id":"agent-a","hidden":true}`, historyManifestV2, userRow)
	writeHistoryConversation(t, base, "conversation:child", `{"id":"child","agent_id":"agent-a","parent_agent_id":"agent-a","is_subagent":true}`, historyManifestV2, userRow)
	writeHistoryConversation(t, base, "conversation:legacy", `{"id":"legacy","agent_id":"agent-a"}`, `{"schema_version":1,"message_format":"pi-ai-message-jsonl","provider_stack":"pi-ai"}`, userRow)
	writeHistoryConversation(t, base, "conversation:moved", `{"id":"other-id","agent_id":"agent-a"}`, historyManifestV2, userRow)
	writeHistoryConversation(t, base, "conversation:empty", `{"id":"empty","agent_id":"agent-a"}`, historyManifestV2)
	writeHistoryConversation(t, base, "conversation:foreign", `{"id":"foreign","agent_id":"agent-b"}`, historyManifestV2, userRow)
	link := filepath.Join(base, "conversations", "link")
	if err := os.Symlink(filepath.Join(base, "conversations", base64.RawURLEncoding.EncodeToString([]byte("conversation:foreign"))), link); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, err := ReadHistory(context.Background(), root, "agent-a")
	if err != nil {
		t.Fatal(err)
	}

	at := func(s string) int64 { return historyNS(t, s) }
	want := History{
		Conversations: []store.ArchiveConversation{
			{ID: "local-conv-2", Title: "Release plan", Messages: []store.Message{
				{Role: "user", Text: "Plan it.", CreatedNS: at("2025-02-01T08:00:00Z")},
				{Role: "assistant", Text: "Planned.", CreatedNS: at("2025-02-01T08:00:01Z")},
			}},
			{ID: "default", Messages: []store.Message{
				{Role: "user", Text: "Check the deploy.", CreatedNS: at("2025-03-01T10:00:00Z")},
				{Role: "assistant", Text: "Pushing now.", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "[action] Bash `git push origin main`: result recorded\n[action] Bash: failed or denied", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "[message to C1 via slack: delivered; the channel returned a message ID]\nDeployed.", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "[message to C1 via slack: outcome not recorded]\nSecond note.", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "[message to C1 via slack: failed]\nRetry note.", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "[action] MessageChannel react via slack: result recorded", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "user", Text: "[via slack from \"Sam & Co\" (U7); unverified channel sender]\n" +
					"[automatic transcription] Book A & B\nping @Agent <now>\n[2 attachment(s) not imported]\n\n[1 image(s) not imported]", CreatedNS: at("2025-03-01T10:00:05Z")},
				{Role: "assistant", Text: "Done.", CreatedNS: at("2026-01-01T00:00:00Z")},
			}},
		},
		Skipped: 2,
		Omitted: 2,
		Warnings: []string{
			"conversations/Y29udmVyc2F0aW9uOm1vdmVk: directory name does not match the conversation record",
			"conversations/Y29udmVyc2F0aW9uOmxlZ2FjeQ: transcript format 1/pi-ai-message-jsonl is not supported",
			`conversation "default": 1 transcript lines are not valid JSON and were skipped`,
			`conversation "default": 1 transcript entries of unsupported shape were skipped`,
			`conversation "default": 1 message parts of unsupported type were skipped`,
			`conversation "default": 1 messages had times earlier than the message before them; they keep transcript order with the earlier message's time`,
			"conversations/link: symbolic link not followed",
		},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("history:\n%s\nwant:\n%s", gotJSON, wantJSON)
	}
}

func TestReadHistoryWithoutConversations(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, err := ReadHistory(context.Background(), root, "agent-a")
	if err != nil || !reflect.DeepEqual(got, History{}) {
		t.Fatalf("ReadHistory = %+v, %v", got, err)
	}
}

func TestMultipartTaskOutputIsNotDialogue(t *testing.T) {
	parts := []historyPart{{Type: "text", Text: "<task-notification>\n<result>"}, {Type: "text", Text: "private tool output"}, {Type: "image"}, {Type: "text", Text: "</result>\n</task-notification>"}}
	if got, _ := historyUserText(parts); got != "" {
		t.Fatalf("tool result became dialogue: %q", got)
	}
	parts = append(parts, historyPart{Type: "text", Text: "Keep this question."})
	if got, _ := historyUserText(parts); got != "Keep this question." {
		t.Fatal(got)
	}
}
