package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRecallSearchTextArgumentsResultsAndScope(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	first, second := conversation(t, s), conversation(t, s)
	long := strings.Repeat("a", 1000) + "NeedleX" + strings.Repeat("é", 500)
	for _, item := range []struct {
		conversation string
		message      Message
	}{
		{first, Message{Role: "user", Text: "short needlex"}},
		{first, Message{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"print('needlex')"}`}},
		{first, Message{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: `{"stdout":"NEEDLEX out"}`}},
		{second, Message{Role: "assistant", Text: long, ProviderData: json.RawMessage(`{"native":"opaque needlex"}`), Images: json.RawMessage(`[{"mimeType":"image/png","data":"AAAA"}]`)}},
	} {
		if err := s.Append(ctx, item.conversation, item.message); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := s.RecallSearch(ctx, "needlex", "", first, 10)
	if err != nil || len(hits) != 4 {
		t.Fatalf("recall = %#v, %v", hits, err)
	}
	newest := hits[0]
	if newest.ConversationID != second || newest.Here || newest.Role != "assistant" || newest.CreatedAt == "" {
		t.Fatalf("newest hit = %#v", newest)
	}
	if len(newest.Snippet) > recallSnippetBytes || !strings.Contains(newest.Snippet, "NeedleX") || !utf8.ValidString(newest.Snippet) {
		t.Fatalf("snippet %d bytes %q", len(newest.Snippet), newest.Snippet)
	}
	if hits[1].Role != "tool" || hits[1].ToolName != "python_repl" || !hits[1].Here || hits[2].Snippet != `{"code":"print('needlex')"}` || hits[3].Snippet != "short needlex" {
		t.Fatalf("tool result, call arguments or text not found: %#v", hits[1:])
	}
	encoded, _ := json.Marshal(hits)
	if strings.Contains(string(encoded), "opaque") || strings.Contains(string(encoded), "AAAA") {
		t.Fatalf("recall leaked provider data or images: %s", encoded)
	}
	here, err := s.RecallSearch(ctx, "needlex", first, first, 10)
	if err != nil || len(here) != 3 {
		t.Fatalf("scope here = %#v, %v", here, err)
	}
	for _, limit := range []int{0, 51} {
		if _, err := s.RecallSearch(ctx, "needlex", "", first, limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	if _, err := s.RecallSearch(ctx, "", "", first, 10); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestRecallReadWholeMessagesRangesAndPages(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv, other := conversation(t, s), conversation(t, s)
	var ids []int64
	for i := 0; i < 8; i++ {
		message := Message{Role: "user", Text: string(rune('a'+i)) + strings.Repeat("x", 3000), Source: Source{Kind: "owner"}}
		if i == 3 {
			message = Message{Role: "assistant", ToolCallID: "c", ToolName: "python_repl", Arguments: `{"code":"` + strings.Repeat("y", 3000) + `"}`}
		}
		if i == 4 {
			message = Message{Role: "tool", ToolCallID: "c", ToolName: "python_repl", Text: strings.Repeat("z", 3000), Images: json.RawMessage(`[{"mimeType":"image/png","data":"AAAAAAAA"}]`)}
		}
		if err := s.Append(ctx, conv, message); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(ctx, other, Message{Role: "user", Text: "noise"}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, history(t, s, conv)[i].ID)
	}
	page, err := s.RecallRead(ctx, "", ids[4], 0, 3, 2, 0, DefaultRecallBytes)
	if err != nil || page.ConversationID != conv || len(page.Messages) != 6 || page.Next != nil {
		t.Fatalf("window = %+v, %v", page, err)
	}
	for i, m := range page.Messages {
		if m.ID != ids[1+i] || m.Partial || len(m.Content) != m.ContentBytes || m.ContentBytes < 3000 {
			t.Fatalf("message %d = %+v", i, m)
		}
	}
	if call, result := page.Messages[2], page.Messages[3]; !strings.Contains(call.Content, "yyy") || call.ToolName != "python_repl" || len(result.Images) != 1 || result.Images[0].Bytes != 6 || page.Messages[0].Source.Kind != "owner" {
		t.Fatalf("call or result = %+v %+v", call, result)
	}
	if encoded, _ := json.Marshal(page); strings.Contains(string(encoded), "AAAAAAAA") {
		t.Fatal("image bytes leaked")
	}
	// A range pages by whole messages; a message larger than the page pages by offset.
	page, err = s.RecallRead(ctx, "", ids[0], ids[7], 0, 0, 0, 7500)
	if err != nil || len(page.Messages) != 2 || page.Next == nil || *page.Next != (RecallCursor{MessageID: ids[2], Through: ids[7]}) {
		t.Fatalf("range page = %+v, %v", page, err)
	}
	var whole string
	cursor := RecallCursor{MessageID: ids[5], Through: ids[5]}
	for pages := 0; ; pages++ {
		page, err = s.RecallRead(ctx, "", cursor.MessageID, cursor.Through, 0, 0, cursor.Offset, 2048)
		if err != nil || len(page.Messages) != 1 || pages > 4 {
			t.Fatalf("offset page = %+v, %v", page, err)
		}
		whole += page.Messages[0].Content
		if page.Next == nil {
			break
		}
		if !page.Messages[0].Partial {
			t.Fatal("cut message not marked partial")
		}
		cursor = *page.Next
	}
	if whole != "f"+strings.Repeat("x", 3000) {
		t.Fatalf("paged message reassembles to %d bytes", len(whole))
	}
	if _, err := s.RecallRead(ctx, "", 1<<40, 0, 0, 0, 0, 2048); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}
	// Scoped to another conversation, an existing row reads as missing.
	if _, err := s.RecallRead(ctx, other, ids[2], 0, 0, 0, 0, 2048); !errors.Is(err, ErrNotFound) {
		t.Fatalf("out-of-scope id: %v", err)
	}
	for _, bad := range [][4]int{{201, 0, 0, 2048}, {0, 201, 0, 2048}, {0, 0, 0, MaxRecallBytes + 1}, {0, 0, 0, MinRecallBytes - 1}, {1, 0, 5, 2048}} {
		if _, err := s.RecallRead(ctx, "", ids[2], 0, bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Fatalf("arguments %v accepted", bad)
		}
	}
}

func TestSummaryRecordsAppendWithStateAndList(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv := conversation(t, s)
	first, err := s.AddSummary(ctx, SummaryRecord{ConversationID: conv, FromID: 1, ThroughID: 5, Text: "one", Model: "p/m", CreatedNS: 1}, func(id int64) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"pointer": json.RawMessage(`1`)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: conv, FromID: 1, ThroughID: 9, PreviousID: first, Text: "two", CreatedNS: 2}, func(int64) (map[string]json.RawMessage, error) {
		return nil, errors.New("projection failed")
	}); err == nil {
		t.Fatal("failed state accepted")
	}
	second, err := s.AddSummary(ctx, SummaryRecord{ConversationID: conv, FromID: 1, ThroughID: 9, PreviousID: first, Text: "two", CreatedNS: 2}, func(id int64) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"pointer": json.RawMessage(strings.Repeat("2", 1))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Summaries(ctx, conv, 0, 0, MaxRecallBytes)
	list := page.Summaries
	if err != nil || len(list) != 2 || page.Next != nil || list[1].ID != second || list[1].PreviousID != first || list[0].Model != "p/m" {
		t.Fatalf("summaries = %+v, %v", page, err)
	}
	if got, err := s.Summary(ctx, second); err != nil || got.Text != "two" {
		t.Fatalf("summary = %+v, %v", got, err)
	}
	if value, _ := s.GetState(ctx, "pointer"); string(value) != "2" {
		t.Fatalf("state = %s", value)
	}
	if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: conv, FromID: 1, ThroughID: 0, Text: "x", CreatedNS: 1}, nil); err == nil {
		t.Fatal("invalid range accepted")
	}
}

// Regression: recall pages are bounded by their JSON encoding, which can be
// six times the content (escaped < > &), and always advance.
func TestRecallPagesFitTransportAndAlwaysAdvance(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv := conversation(t, s)
	escaped := strings.Repeat("<", 60000)
	for _, text := range []string{escaped, escaped, "😀a" + strings.Repeat("é", 3000)} {
		if err := s.Append(ctx, conv, Message{Role: "user", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	rows := history(t, s, conv)
	for _, size := range []int{MinRecallBytes, DefaultRecallBytes, MaxRecallBytes} {
		cursor := &RecallCursor{MessageID: rows[0].ID, Through: rows[2].ID}
		var whole []string
		for pages := 0; cursor != nil; pages++ {
			page, err := s.RecallRead(ctx, "", cursor.MessageID, cursor.Through, 0, 0, cursor.Offset, size)
			if err != nil || pages > 1000 {
				t.Fatalf("page %d: %v", pages, err)
			}
			encoded, _ := json.Marshal(page)
			if len(encoded) > size {
				t.Fatalf("max_bytes %d: page encodes to %d bytes", size, len(encoded))
			}
			if page.Next != nil && *page.Next == *cursor {
				t.Fatalf("cursor did not advance: %+v", cursor)
			}
			for _, m := range page.Messages {
				if m.Offset == 0 {
					whole = append(whole, "")
				}
				whole[len(whole)-1] += m.Content
			}
			cursor = page.Next
		}
		if len(whole) != 3 || whole[0] != escaped || whole[2] != rows[2].Text {
			t.Fatalf("max_bytes %d: messages did not reassemble", size)
		}
	}
	// Summary records page the same way, a record larger than a page by offset.
	for i := 0; i < 13; i++ {
		text := strings.Repeat("&", 20480)
		if i == 5 {
			text = strings.Repeat("<", 45000)
		}
		if _, err := s.AddSummary(ctx, SummaryRecord{ConversationID: conv, FromID: 1, ThroughID: 2, Text: text, CreatedNS: 1}, func(int64) (map[string]json.RawMessage, error) { return nil, nil }); err != nil {
			t.Fatal(err)
		}
	}
	for _, size := range []int{MinRecallBytes, MaxRecallBytes} {
		texts := map[int64]string{}
		cursor := &SummaryCursor{}
		for pages := 0; cursor != nil; pages++ {
			page, err := s.Summaries(ctx, conv, cursor.From, cursor.Offset, size)
			encoded, _ := json.Marshal(page)
			if err != nil || len(encoded) > size || len(page.Summaries) == 0 || pages > 2000 {
				t.Fatalf("max_bytes %d: summaries page of %d bytes, %v", size, len(encoded), err)
			}
			if page.Next != nil && *page.Next == *cursor {
				t.Fatalf("summaries cursor did not advance: %+v", cursor)
			}
			for _, v := range page.Summaries {
				texts[v.ID] += v.Text
			}
			cursor = page.Next
		}
		if len(texts) != 13 {
			t.Fatalf("max_bytes %d: %d summaries", size, len(texts))
		}
		for _, text := range texts {
			if text != strings.Repeat("&", 20480) && text != strings.Repeat("<", 45000) {
				t.Fatalf("max_bytes %d: summary text did not reassemble (%d bytes)", size, len(text))
			}
		}
	}
}
