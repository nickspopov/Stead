package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/cases"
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

// Filters apply before the limit: an owner row behind more than 50 newer
// copies is found, pages follow next_through without gaps or duplicates, and
// neither search nor neighbour reads cross into another conversation.
func TestRecallSearchPageSourceRangeAndCursor(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	resident, other := conversation(t, s), conversation(t, s)
	owner := Source{Kind: "owner", Via: "slack", Relation: "owner"}
	appendRow := func(conv string, m Message) int64 {
		t.Helper()
		if err := s.Append(ctx, conv, m); err != nil {
			t.Fatal(err)
		}
		rows := history(t, s, conv)
		return rows[len(rows)-1].ID
	}
	decision := appendRow(resident, Message{Role: "user", Text: "Decision: keep the kettle", Source: owner})
	legacy := appendRow(resident, Message{Role: "user", Text: "legacy kettle row"})
	var residentIDs, otherIDs []int64
	for i := 0; i < 60; i++ {
		residentIDs = append(residentIDs, appendRow(resident, Message{Role: "assistant", Text: fmt.Sprintf("kettle copy %d", i), Source: Source{Kind: "assistant"}}))
		otherIDs = append(otherIDs, appendRow(other, Message{Role: "user", Text: "kettle elsewhere", Source: Source{Kind: "agent", ID: fmt.Sprintf("child-%d", i%2), Relation: "child"}}))
	}
	if hits, err := s.RecallSearch(ctx, "kettle", resident, resident, 50); err != nil || hits[49].MessageID != residentIDs[10] {
		t.Fatalf("unfiltered search = %v", err)
	}
	page, err := s.RecallSearchPage(ctx, RecallSearchQuery{Query: "KETTLE", Only: resident, Here: resident, Source: RecallSourceFilter{Kind: "owner", Relation: "owner"}, Page: true, Limit: 50})
	if err != nil || len(page.Hits) != 1 || page.Hits[0].MessageID != decision || !page.Hits[0].Here || page.NextThrough != 0 {
		t.Fatalf("owner search = %+v, %v", page, err)
	}
	for _, source := range []RecallSourceFilter{{Kind: "user"}, {Via: "local"}, {Kind: "assistant", ID: "x"}} {
		if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "legacy", Source: source, Limit: 50}); err != nil || len(page.Hits) != 0 {
			t.Fatalf("source %+v matched %+v, %v", source, page.Hits, err)
		}
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "kettle", Source: RecallSourceFilter{ID: "child-1"}, Limit: 50}); err != nil || len(page.Hits) != 30 || page.Hits[0].MessageID != otherIDs[59] {
		t.Fatalf("source id search = %d hits, %v", len(page.Hits), err)
	}
	want := append([]int64{decision, legacy}, residentIDs...)
	var got []int64
	query := RecallSearchQuery{Query: "kettle", Only: resident, Page: true, Limit: 50}
	for pages := 0; ; pages++ {
		page, err = s.RecallSearchPage(ctx, query)
		if err != nil || pages > 2 {
			t.Fatalf("page %d: %v", pages, err)
		}
		for _, hit := range page.Hits {
			if hit.ConversationID != resident {
				t.Fatalf("hit from another conversation: %+v", hit)
			}
			got = append(got, hit.MessageID)
		}
		if page.NextThrough == 0 {
			break
		}
		query.Through = page.NextThrough
	}
	if len(got) != len(want) {
		t.Fatalf("pages returned %d hits, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[len(want)-1-i] {
			t.Fatalf("hit %d = %d, want %d", i, got[i], want[len(want)-1-i])
		}
	}
	// A range of interleaved IDs keeps its bounds and, with Only, its conversation.
	from, through := residentIDs[20], residentIDs[29]
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "kettle", Only: resident, From: from, Through: through, Limit: 50}); err != nil || len(page.Hits) != 10 || page.Hits[0].MessageID != through || page.Hits[9].MessageID != from {
		t.Fatalf("range in resident = %+v, %v", page, err)
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "kettle", From: from, Through: through, Limit: 50}); err != nil || len(page.Hits) != 19 {
		t.Fatalf("range in all = %d hits, %v", len(page.Hits), err)
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "kettle", Only: resident, From: from, Through: through, Page: true, Limit: 10}); err != nil || len(page.Hits) != 10 || page.NextThrough != 0 {
		t.Fatalf("exactly full range page = %+v, %v", page, err)
	}
	for _, bad := range []RecallSearchQuery{{From: 5, Through: 4}, {From: -1}, {Through: -1}} {
		bad.Query, bad.Limit = "kettle", 10
		if _, err := s.RecallSearchPage(ctx, bad); err == nil {
			t.Fatalf("range %d..%d accepted", bad.From, bad.Through)
		}
	}
	// Neighbours of a hit come from its conversation only, also at its start.
	read, err := s.RecallRead(ctx, resident, residentIDs[0], 0, 5, 2, 0, DefaultRecallBytes)
	if err != nil || len(read.Messages) != 5 || read.Messages[0].ID != decision || read.Messages[0].Source.Kind != "owner" || read.Messages[1].Source != nil || read.Messages[4].ID != residentIDs[2] {
		t.Fatalf("neighbours = %+v, %v", read, err)
	}
	if _, err := s.RecallRead(ctx, resident, otherIDs[0], 0, 1, 1, 0, DefaultRecallBytes); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other conversation read: %v", err)
	}
}

// The default stays SQLite LIKE (ASCII case only); CaseFold compares under
// Unicode full case folding and still returns the original text.
func TestRecallSearchCaseFold(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv := conversation(t, s)
	long := strings.Repeat("x", 1000) + "Cr\u00e8me BR\u00db\u004c\u00c9E" + strings.Repeat("y", 1000)
	for _, m := range []Message{
		{Role: "user", Text: long},
		{Role: "user", Text: "Ma\u00dfstab 1:100", Source: Source{Kind: "owner", Via: "local", RequestID: "r1"}},
		{Role: "user", Text: "\u039f\u0394\u03a5\u03a3\u03a3\u0395\u03a5\u03a3 sailed"},
		{Role: "user", Text: "Cafe\u0301 decomposed"},
		{Role: "user", Text: "50\u00e9% off"},
		{Role: "user", Text: "50\u00e9x off"},
		{Role: "assistant", ToolCallID: "c", ToolName: "python_repl", Arguments: "{\"code\":\"print('\u00dcn\u00efcode')\"}"},
	} {
		if err := s.Append(ctx, conv, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		query, want string
		like        bool
	}{
		{"cr\u00e8me br\u00fbl\u00e9e", "Cr\u00e8me BR\u00db\u004c\u00c9E", false},
		{"CR\u00e8ME", "Cr\u00e8me", true},
		{"MASSSTAB", "Ma\u00dfstab", false},
		{"ma\u00dfstab", "Ma\u00dfstab", true},
		{"\u03bf\u03b4\u03c5\u03c3\u03c3\u03b5\u03c5\u03c2", "\u039f\u0394\u03a5\u03a3\u03a3\u0395\u03a5\u03a3 sailed", false},
		{"\u00dcN\u00cfCODE", "{\"code\":\"print('\u00dcn\u00efcode')\"}", false},
		{"\u00e9%", "50\u00e9% off", true},
		{"caf\u00e9", "", false},
	} {
		for _, fold := range []bool{false, true} {
			page, err := s.RecallSearchPage(ctx, RecallSearchQuery{Query: c.query, Only: conv, CaseFold: fold, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			found := len(page.Hits) == 1 && c.want != "" && strings.Contains(page.Hits[0].Snippet, c.want) && len(page.Hits[0].Snippet) <= recallSnippetBytes
			if found != (fold && c.want != "" || c.like) || len(page.Hits) > 1 {
				t.Fatalf("%q casefold=%v = %+v", c.query, fold, page.Hits)
			}
		}
	}
	page, err := s.RecallSearchPage(ctx, RecallSearchQuery{Query: "massstab", CaseFold: true, Source: RecallSourceFilter{Kind: "owner"}, Page: true, Limit: 1})
	if err != nil || len(page.Hits) != 1 || *page.Hits[0].Source != (RecallSource{Kind: "owner", Via: "local"}) {
		t.Fatalf("source of hit = %+v, %v", page.Hits, err)
	}
	if hits, _ := s.RecallSearch(ctx, "stab", conv, conv, 10); len(hits) != 1 || hits[0].Source != nil {
		t.Fatalf("list hits carry a source: %+v", hits)
	}
	fold := cases.Fold()
	for _, text := range []string{long, "Ma\u00dfstab \u03a3\u03c2 \u0130i \u212a \ufb03"} {
		var perRune strings.Builder
		for _, r := range text {
			perRune.WriteString(fold.String(string(r)))
		}
		if perRune.String() != fold.String(text) {
			t.Fatalf("folding of %q depends on context", text)
		}
	}
}

// Kind owner keeps only rows the owner sent, like internal/context requester,
// before the limit; paged hits show the event, list hits read no source.
func TestRecallSearchOwnerRuleAndListCost(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	conv := conversation(t, s)
	slackOwner := Source{Kind: "owner", Via: "slack", Relation: "owner"}
	rows := []Message{
		{Role: "user", Text: "plan local", Source: Source{Kind: "owner", Via: "local"}},
		{Role: "user", Text: "plan slack", Source: slackOwner},
	}
	for i := 0; i < 20; i++ {
		rows = append(rows,
			Message{Role: "user", Text: "plan unchecked", Source: Source{Kind: "owner", Via: "slack"}},
			Message{Role: "user", Text: "plan attachment", Source: Source{Kind: "owner", Via: "slack", Relation: "owner", Event: "attachment-update"}},
			Message{Role: "tool", ToolCallID: "c", ToolName: "python_repl", Text: "plan tool", Source: Source{Kind: "owner"}},
			Message{Role: "user", Text: "plan legacy"},
		)
	}
	ids, err := s.AppendBatch(ctx, conv, rows)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.RecallSearchPage(ctx, RecallSearchQuery{Query: "plan", Source: RecallSourceFilter{Kind: "owner"}, Page: true, Limit: 2})
	if err != nil || len(page.Hits) != 2 || page.Hits[0].MessageID != ids[1] || page.Hits[1].MessageID != ids[0] || page.NextThrough != 0 {
		t.Fatalf("owner hits = %+v, %v", page, err)
	}
	if *page.Hits[0].Source != (RecallSource{Kind: "owner", Via: "slack", Relation: "owner"}) {
		t.Fatalf("owner source = %+v", page.Hits[0].Source)
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "attachment", Page: true, Limit: 1}); err != nil || page.Hits[0].Source.Event != "attachment-update" || page.NextThrough == 0 {
		t.Fatalf("event hit = %+v, %v", page, err)
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "plan", Source: RecallSourceFilter{Kind: "owner", Via: "slack", Relation: "owner"}, Page: true, Limit: 50}); err != nil || len(page.Hits) != 1 {
		t.Fatalf("explicit slack owner = %+v, %v", page, err)
	}
	// The list form does not decode provenance and has no cursor.
	if _, err = s.db.ExecContext(ctx, `UPDATE messages SET source='not json' WHERE id=?`, ids[len(ids)-1]); err != nil {
		t.Fatal(err)
	}
	if page, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "plan", Limit: 1}); err != nil || len(page.Hits) != 1 || page.Hits[0].Source != nil || page.NextThrough != 0 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	if _, err = s.RecallSearchPage(ctx, RecallSearchQuery{Query: "plan", Page: true, Limit: 1}); err == nil {
		t.Fatal("page decoded a malformed source without error")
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
