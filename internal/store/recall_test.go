package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRecallSnippetsWithoutProviderData(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	first, second := conversation(t, s), conversation(t, s)
	long := strings.Repeat("a", 1000) + "NeedleX" + strings.Repeat("é", 500)
	for _, item := range []struct {
		conversation string
		message      Message
	}{
		{first, Message{Role: "user", Text: "short needlex"}},
		{second, Message{Role: "assistant", Text: long, ProviderData: json.RawMessage(`{"native":"opaque"}`), Images: json.RawMessage(`[{"mimeType":"image/png","data":"AAAA"}]`)}},
	} {
		if err := s.Append(ctx, item.conversation, item.message); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.Recall(ctx, "needlex", 10)
	if err != nil || len(hits) != 2 {
		t.Fatalf("recall = %#v, %v", hits, err)
	}
	newest := hits[0]
	if newest.ConversationID != second || newest.Role != "assistant" || newest.MessageID <= hits[1].MessageID || newest.CreatedAt == "" {
		t.Fatalf("newest hit = %#v", newest)
	}
	if len(newest.Snippet) > recallSnippetBytes || !strings.Contains(newest.Snippet, "NeedleX") || !strings.HasPrefix(newest.Snippet, "a") || !utf8.ValidString(newest.Snippet) {
		t.Fatalf("snippet %d bytes %q", len(newest.Snippet), newest.Snippet)
	}
	encoded, _ := json.Marshal(hits)
	if strings.Contains(string(encoded), "opaque") || strings.Contains(string(encoded), "AAAA") {
		t.Fatalf("recall leaked provider data or images: %s", encoded)
	}
	if hits[1].Snippet != "short needlex" {
		t.Fatalf("short text clipped: %q", hits[1].Snippet)
	}
	if one, err := s.Recall(ctx, "needlex", 1); err != nil || len(one) != 1 || one[0].MessageID != newest.MessageID {
		t.Fatalf("limit 1 = %#v, %v", one, err)
	}
	for _, limit := range []int{0, 51} {
		if _, err := s.Recall(ctx, "needlex", limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	if _, err := s.Recall(ctx, "", 10); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestAroundWindow(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv, other := conversation(t, s), conversation(t, s)
	var ids []int64
	for i := 0; i < 8; i++ {
		text := string(rune('a'+i)) + strings.Repeat("x", 3000)
		if err := s.Append(ctx, conv, Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(ctx, other, Message{Role: "user", Text: "noise"}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, history(t, s, conv)[i].ID)
	}
	window, err := s.Around(ctx, ids[4], 3, 2)
	if err != nil || window.ConversationID != conv || len(window.Messages) != 6 {
		t.Fatalf("window = %+v, %v", window, err)
	}
	for i, m := range window.Messages {
		if m.ID != ids[1+i] || len(m.Text.Text) != 2000 || !m.Text.Truncated() {
			t.Fatalf("message %d = id %d text %d bytes", i, m.ID, len(m.Text.Text))
		}
	}
	edge, err := s.Around(ctx, ids[0], 3, 0)
	if err != nil || len(edge.Messages) != 1 || edge.Messages[0].ID != ids[0] {
		t.Fatalf("edge window = %+v, %v", edge, err)
	}
	if _, err := s.Around(ctx, 1<<40, 3, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}
	if _, err := s.Around(ctx, ids[0], 11, 0); err == nil {
		t.Fatal("before 11 accepted")
	}
	if _, err := s.Around(ctx, ids[0], 0, 11); err == nil {
		t.Fatal("after 11 accepted")
	}
}

func TestAroundMaxWindowFitsHostResultBound(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv := conversation(t, s)
	// Quotes and newlines double under JSON escaping.
	big := strings.Repeat("\"\n", 5000)
	output, _ := json.Marshal(map[string]string{"stdout": big, "stderr": big, "value": big, "error": big})
	code, _ := json.Marshal(map[string]string{"code": big})
	var ids []int64
	for i := 0; i < 21; i++ {
		message := Message{Role: "tool", ToolCallID: "c", ToolName: "python_repl", Text: string(output)}
		if i%2 == 0 {
			message = Message{Role: "assistant", Text: big, ToolCallID: "c", Arguments: string(code)}
		}
		if err := s.Append(ctx, conv, message); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, history(t, s, conv)[i].ID)
	}
	window, err := s.Around(ctx, ids[10], 10, 10)
	if err != nil || len(window.Messages) != 21 {
		t.Fatalf("window %d messages, %v", len(window.Messages), err)
	}
	encoded, _ := json.Marshal(window)
	if len(encoded) >= 256<<10 {
		t.Fatalf("max window encodes to %d bytes", len(encoded))
	}
	if !window.Messages[1].Stdout.Truncated() || window.Messages[1].Stdout.Text == "" {
		t.Fatalf("tool stdout not extracted and clipped: %+v", window.Messages[1].Stdout)
	}
}
