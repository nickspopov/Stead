package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestMessageViewsAreBoundedAndSafe(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, id, "hello 👋")
	if err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(map[string]string{"stdout": strings.Repeat("λ", 50), "stderr": "", "value": "2", "error": ""})
	_, err = s.AppendBatch(ctx, id, []Message{
		{Role: "assistant", Text: "", ProviderData: json.RawMessage(`{"secret":"opaque"}`)},
		{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"print(1+1)"}`},
		{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: string(result), Images: json.RawMessage(`[{"mimeType":"image/png","data":"AAAA"}]`)},
		{Role: "tool", ToolCallID: "c2", ToolName: "python_repl", Text: "not json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRun(ctx, run, "completed", &Message{Role: "assistant", Text: "έτοιμο"}); err != nil {
		t.Fatal(err)
	}

	page, more, err := s.MessagePage(ctx, id, 0, 3, 10)
	if err != nil || !more || len(page) != 3 {
		t.Fatalf("page=%d more=%v err=%v", len(page), more, err)
	}
	if page[0].Role != "tool" || page[0].Images != 1 || page[0].Stdout.Bytes != 100 || page[0].Stdout.Text != strings.Repeat("λ", 5) || !page[0].Stdout.Truncated() || page[0].Value.Text != "2" {
		t.Fatalf("tool view = %+v", page[0])
	}
	if page[1].Text.Text != "not json" || page[1].Stdout.Bytes != 0 {
		t.Fatalf("non-JSON tool view = %+v", page[1])
	}
	if page[2].Text.Text != "έτοιμ" || page[2].ID <= page[1].ID {
		t.Fatalf("final view = %+v", page[2])
	}
	older, more, err := s.MessagePage(ctx, id, page[0].ID, 50, 100)
	if err != nil || more || len(older) != 3 {
		t.Fatalf("older=%d more=%v err=%v", len(older), more, err)
	}
	if older[0].Text.Text != "hello 👋" || older[2].Code.Text != "print(1+1)" || older[2].ToolCallID != "c1" {
		t.Fatalf("older = %+v", older)
	}
	raw, _ := json.Marshal(older)
	if strings.Contains(string(raw), "opaque") || strings.Contains(string(raw), "AAAA") {
		t.Fatalf("view leaked provider data or image bytes: %s", raw)
	}
	after, more, err := s.MessagesAfter(ctx, id, older[2].ID, 2, 100)
	if err != nil || !more || len(after) != 2 || after[0].ID != page[0].ID {
		t.Fatalf("after=%+v more=%v err=%v", after, more, err)
	}
	if _, _, err = s.MessagePage(ctx, id, 0, MaxViewPage+1, 10); err == nil {
		t.Fatal("oversized page accepted")
	}
	if _, _, err = s.MessagePage(ctx, "missing", 0, 1, 10); err == nil {
		t.Fatal("missing conversation accepted")
	}
}

func TestConversationViewsOrderByLatestRun(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	idle, _ := s.CreateConversation(ctx)
	first, _ := s.CreateConversation(ctx)
	second, _ := s.CreateConversation(ctx)
	if _, err = s.StartRun(ctx, first, "a"); err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, second, "b")
	if err != nil {
		t.Fatal(err)
	}
	views, err := s.ConversationViews(ctx)
	if err != nil || len(views) != 3 {
		t.Fatalf("views=%+v err=%v", views, err)
	}
	if views[0].ID != second || views[0].RunID != run || views[0].RunStatus != "running" || views[0].Messages != 1 || views[1].ID != first || views[2].ID != idle || views[2].RunID != "" || views[0].FirstUserText != "b" {
		t.Fatalf("views = %+v", views)
	}
	one, err := s.ConversationView(ctx, second)
	if err != nil || one != views[0] {
		t.Fatalf("one=%+v err=%v", one, err)
	}
	if _, err = s.ConversationView(ctx, "missing"); err == nil {
		t.Fatal("missing conversation view")
	}
	if owner, err := s.RunConversation(ctx, run); err != nil || owner != second {
		t.Fatalf("run owner=%q err=%v", owner, err)
	}
	if _, err = s.RunConversation(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run err=%v", err)
	}
}
