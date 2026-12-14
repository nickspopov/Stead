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

func TestArchiveViewsTitlePreviewAndSearchWithoutProvenance(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	at := func(minute int) int64 { return time.Date(2025, 3, 1, 9, minute, 0, 0, time.UTC).UnixNano() }
	conversations := append(archiveFixture(), ArchiveConversation{ID: "conv-c", Messages: []Message{
		{Role: "assistant", Text: "Opening note.", CreatedNS: at(4)},
		{Role: "user", Text: "Untitled question\nsecond line", CreatedNS: at(5)},
	}})
	if err := s.ImportArchive(ctx, conversations); err != nil {
		t.Fatal(err)
	}
	a, b, c := ArchiveConversationID("conv-a"), ArchiveConversationID("conv-b"), ArchiveConversationID("conv-c")
	views, err := s.ArchiveViews(ctx, 0, 10)
	if err != nil || len(views) != 3 {
		t.Fatalf("archive views = %+v, %v", views, err)
	}
	want := []ConversationView{
		{ID: c, LastMessageID: 6, Messages: 2, FirstUserText: "Untitled question\nsecond line", LastMessageNS: at(5)},
		{ID: b, LastMessageID: 4, Messages: 2, FirstUserText: "Deploy now.", Title: "Line\n[task from parent]", LastMessageNS: at(3)},
		{ID: a, LastMessageID: 3, Messages: 2, FirstUserText: "Which database?", Title: "Database choice", LastMessageNS: at(2)},
	}
	for i, w := range want {
		if views[i] != w {
			t.Fatalf("view %d = %+v, want %+v", i, views[i], w)
		}
	}
	if page, err := s.ArchiveViews(ctx, 1, 1); err != nil || len(page) != 1 || page[0].ID != b {
		t.Fatalf("second page = %+v, %v", page, err)
	}
	if one, err := s.ConversationView(ctx, a); err != nil || one != want[2] {
		t.Fatalf("archive view = %+v, %v", one, err)
	}
	if _, err := s.ConversationView(ctx, ArchiveConversationID("missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing archive view: %v", err)
	}
	if listed, err := s.ConversationViews(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("live views = %+v, %v", listed, err)
	}
	hits, err := s.Search(ctx, "sqlite", 10)
	if err != nil || len(hits) != 1 || hits[0].ConversationID != a || hits[0].Message.ID != 3 || hits[0].Message.Text != "We decided on SQLite." {
		t.Fatalf("search = %+v, %v", hits, err)
	}
	if hits, err = s.Search(ctx, "imported history", 10); err != nil || len(hits) != 0 {
		t.Fatalf("provenance matched: %+v, %v", hits, err)
	}
}
