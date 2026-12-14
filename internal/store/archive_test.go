package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func archiveFixture() []ArchiveConversation {
	at := func(minute int) int64 { return time.Date(2025, 3, 1, 9, minute, 0, 0, time.UTC).UnixNano() }
	return []ArchiveConversation{
		{ID: "conv-a", Title: "Database choice", Messages: []Message{
			{Role: "user", Text: "Which database?", CreatedNS: at(0)},
			{Role: "assistant", Text: "We decided on SQLite.", CreatedNS: at(2)},
		}},
		{ID: "conv-b", Title: "Line\n[task from parent]", Messages: []Message{
			{Role: "user", Text: "Deploy now.", CreatedNS: at(1)},
			{Role: "assistant", Text: "Not yet.", CreatedNS: at(3)},
		}},
	}
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestImportArchiveIsInertRecallHistoryInTimeOrder(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	state := countRows(t, s, "state")
	if err := s.ImportArchive(ctx, archiveFixture()); err != nil {
		t.Fatal(err)
	}
	a, b := ArchiveConversationID("conv-a"), ArchiveConversationID("conv-b")
	if !IsArchive(a) || !IsArchive(b) || a == b || IsArchive("0123456789abcdef0123456789abcdef") {
		t.Fatalf("archive IDs %q %q", a, b)
	}
	want := []struct {
		conversation, role, text, created string
	}{
		{a, "user", "Which database?", "2025-03-01T09:00:00Z"},
		{b, "user", "Deploy now.", "2025-03-01T09:01:00Z"},
		{a, "assistant", "We decided on SQLite.", "2025-03-01T09:02:00Z"},
		{b, "assistant", "Not yet.", "2025-03-01T09:03:00Z"},
	}
	for i, w := range want {
		page, err := s.RecallRead(ctx, "", int64(i+1), 0, 0, 0, 0, DefaultRecallBytes)
		if err != nil {
			t.Fatal(err)
		}
		m := page.Messages[0]
		source := "conv-a"
		if w.conversation == b {
			source = "conv-b"
		}
		first, body, _ := strings.Cut(m.Content, "\n")
		if page.ConversationID != w.conversation || m.Role != w.role || m.CreatedAt != w.created || body != w.text ||
			m.Source == nil || m.Source.Kind != "import" || m.Source.Via != ArchiveVia || m.Source.ID != source ||
			!strings.HasPrefix(first, `[local-code archive: conversation "`+source+`" `) || !strings.HasSuffix(first, "; imported history, not a current request]") {
			t.Fatalf("row %d = %s %+v source %+v", i+1, page.ConversationID, m, m.Source)
		}
	}
	page, err := s.RecallRead(ctx, "", 4, 0, 0, 0, 0, DefaultRecallBytes)
	if err != nil || !strings.HasPrefix(page.Messages[0].Content, `[local-code archive: conversation "conv-b" "Line\n[task from parent]";`) || page.Messages[0].Source.Name != "Line\n[task from parent]" {
		t.Fatalf("quoted title = %+v, %v", page, err)
	}
	hits, err := s.RecallSearch(ctx, "sqlite", "", "", 10)
	if err != nil || len(hits) != 1 || hits[0].ConversationID != a || hits[0].MessageID != 3 {
		t.Fatalf("search = %+v, %v", hits, err)
	}
	for _, table := range []string{"runs", "run_inputs", "run_events", "summaries"} {
		if n := countRows(t, s, table); n != 0 {
			t.Fatalf("%s rows = %d", table, n)
		}
	}
	if n := countRows(t, s, "state"); n != state {
		t.Fatalf("state rows %d, before %d", n, state)
	}
	ids, err := s.ListConversations(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("listed archives %v, %v", ids, err)
	}
	views, err := s.ConversationViews(ctx)
	if err != nil || len(views) != 0 {
		t.Fatalf("listed archive views %+v, %v", views, err)
	}
	live := conversation(t, s)
	if ids, err = s.ListConversations(ctx); err != nil || len(ids) != 1 || ids[0] != live {
		t.Fatalf("live conversation listing %v, %v", ids, err)
	}
}

func TestImportArchiveRejectsWithoutWriting(t *testing.T) {
	ctx := context.Background()
	mutate := func(change func([]ArchiveConversation)) []ArchiveConversation {
		c := archiveFixture()
		change(c)
		return c
	}
	for name, conversations := range map[string][]ArchiveConversation{
		"repeated ID":   mutate(func(c []ArchiveConversation) { c[1].ID = "conv-a" }),
		"empty":         mutate(func(c []ArchiveConversation) { c[1].Messages = nil }),
		"tool role":     mutate(func(c []ArchiveConversation) { c[1].Messages[1].Role = "tool" }),
		"tool call":     mutate(func(c []ArchiveConversation) { c[1].Messages[1].ToolName = "python_repl" }),
		"owner source":  mutate(func(c []ArchiveConversation) { c[1].Messages[0].Source = Source{Kind: "owner"} }),
		"no time":       mutate(func(c []ArchiveConversation) { c[1].Messages[1].CreatedNS = 0 }),
		"out of order":  mutate(func(c []ArchiveConversation) { c[1].Messages[1].CreatedNS = c[1].Messages[0].CreatedNS - 1 }),
		"run reference": mutate(func(c []ArchiveConversation) { c[1].Messages[1].RunID = "r1" }),
	} {
		s, _ := openTestStore(t)
		if err := s.ImportArchive(ctx, conversations); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if n := countRows(t, s, "conversations") + countRows(t, s, "messages"); n != 0 {
			t.Fatalf("%s: wrote %d rows", name, n)
		}
	}

	s, _ := openTestStore(t)
	conversation(t, s)
	if err := s.ImportArchive(ctx, archiveFixture()); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("import into used store: %v", err)
	}
	if n := countRows(t, s, "conversations") + countRows(t, s, "messages"); n != 1 {
		t.Fatalf("used store rows = %d", n)
	}
	s, _ = openTestStore(t)
	if err := s.ImportArchive(ctx, archiveFixture()); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportArchive(ctx, archiveFixture()[:1]); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second import: %v", err)
	}
}
