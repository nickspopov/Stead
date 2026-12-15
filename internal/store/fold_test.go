package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// foldStore returns a store whose Resident has n messages, each followed by
// a message of an ordinary conversation, so the Resident's IDs are not
// consecutive.
func foldStore(t *testing.T, n int) (*Store, string, string, []int64, []int64) {
	t.Helper()
	ctx := context.Background()
	s, path := openTestStore(t)
	ordinary := conversation(t, s)
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var own, other []int64
	for i := range n {
		ids, err := s.AppendBatch(ctx, resident, []Message{{Role: "user", Text: fmt.Sprint("r", i)}})
		if err != nil {
			t.Fatal(err)
		}
		own = append(own, ids[0])
		if ids, err = s.AppendBatch(ctx, ordinary, []Message{{Role: "user", Text: fmt.Sprint("o", i)}}); err != nil {
			t.Fatal(err)
		}
		other = append(other, ids[0])
	}
	return s, path, resident, own, other
}

func foldRecord(conversation string, level int, from, through int64, text string) SummaryRecord {
	return SummaryRecord{ConversationID: conversation, FromID: from, ThroughID: through, Text: text, Model: "p/m", CreatedNS: 1, Level: level}
}

func TestAddFoldWritesOnlyWhileOnAtTheEpoch(t *testing.T) {
	ctx := context.Background()
	s, _, resident, m, other := foldStore(t, 4)
	refused := func(name string, r SummaryRecord, epoch int64) {
		t.Helper()
		if _, err := s.AddFold(ctx, r, epoch); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := s.FoldAt(ctx, r.ConversationID, r.Level, r.FromID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s left a record: %v", name, err)
		}
	}
	fold := foldRecord(resident, 1, m[0], m[1], "first")
	var conversationOfOther string
	if err := s.db.QueryRow("SELECT conversation_id FROM messages WHERE id=?", other[0]).Scan(&conversationOfOther); err != nil {
		t.Fatal(err)
	}
	refused("ordinary conversation", foldRecord(conversationOfOther, 1, other[0], other[1], "x"), 1)
	refused("future epoch", fold, 2)
	if err := s.TransitionResident(ctx, resident, 1, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	refused("stopping", fold, 1)
	if err := s.TransitionResident(ctx, resident, 1, ResidentStopping, ResidentOff); err != nil {
		t.Fatal(err)
	}
	refused("off", fold, 1)
	if err := s.TransitionResident(ctx, resident, 1, ResidentOff, ResidentOn); err != nil {
		t.Fatal(err)
	}
	refused("stale epoch", fold, 1)
	got, err := s.AddFold(ctx, fold, 2)
	if err != nil || got.ID == 0 {
		t.Fatalf("on at epoch 2: %+v %v", got, err)
	}
	if err := s.TransitionResident(ctx, resident, 2, ResidentOn, ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFold(ctx, fold, 2); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("existing start while stopping: %v", err)
	}
}

func TestAddFoldKeepsTheFirstRecordPerLevelAndStart(t *testing.T) {
	ctx := context.Background()
	s, path, resident, m, other := foldStore(t, 6)
	first, err := s.AddFold(ctx, foldRecord(resident, 1, m[0], m[1], "first"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.AddFold(ctx, foldRecord(resident, 1, m[0], m[2], "second"), 1); err != nil || got != first {
		t.Fatalf("duplicate start %+v %v", got, err)
	}
	for name, r := range map[string]SummaryRecord{
		"overlapping start":      foldRecord(resident, 1, m[1], m[2], "x"),
		"covering a later start": foldRecord(resident, 1, m[3], m[5], "x"),
		"other's from":           foldRecord(resident, 1, other[2], m[3], "x"),
		"other's through":        foldRecord(resident, 1, m[2], other[3], "x"),
	} {
		if name == "covering a later start" {
			if _, err := s.AddFold(ctx, foldRecord(resident, 1, m[4], m[4], "later"), 1); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.AddFold(ctx, r, 1); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, r := range map[string]SummaryRecord{
		"level 0":       foldRecord(resident, 0, m[2], m[3], "x"),
		"empty text":    foldRecord(resident, 1, m[2], m[3], ""),
		"reversed":      foldRecord(resident, 1, m[3], m[2], "x"),
		"with an ID":    {ID: 9, ConversationID: resident, FromID: m[2], ThroughID: m[3], Text: "x", CreatedNS: 1, Level: 1},
		"with previous": {PreviousID: first.ID, ConversationID: resident, FromID: m[2], ThroughID: m[3], Text: "x", CreatedNS: 1, Level: 1},
	} {
		if _, err := s.AddFold(ctx, r, 1); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	adjacent, err := s.AddFold(ctx, foldRecord(resident, 1, m[2], m[3], "adjacent"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FoldAt(ctx, resident, 0, m[0]); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("level 0 lookup: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, want := range []SummaryRecord{first, adjacent} {
		if got, err := reopened.FoldAt(ctx, resident, 1, want.FromID); err != nil || got != want {
			t.Fatalf("reopened %+v %v", got, err)
		}
	}
	if got, err := reopened.AddFold(ctx, foldRecord(resident, 1, m[0], m[1], "after reopen"), 1); err != nil || got != first {
		t.Fatalf("duplicate after reopen %+v %v", got, err)
	}
}

func TestAddFoldConcurrentWritersConverge(t *testing.T) {
	ctx := context.Background()
	s, _, resident, m, _ := foldStore(t, 2)
	var wg sync.WaitGroup
	ids := make(chan int64, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.AddFold(ctx, foldRecord(resident, 1, m[0], m[i%2], fmt.Sprint("writer ", i)), 1)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- r.ID
		}()
	}
	wg.Wait()
	close(ids)
	var first int64
	for id := range ids {
		if first == 0 {
			first = id
		}
		if id != first {
			t.Fatalf("writers saw records %d and %d", first, id)
		}
	}
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM summaries").Scan(&count); err != nil || count != 1 {
		t.Fatalf("records %d %v", count, err)
	}
}

func TestAddFoldMergesConsecutiveLowerRecords(t *testing.T) {
	ctx := context.Background()
	s, path, resident, m, _ := foldStore(t, 40)
	add := func(level int, from, through int64) SummaryRecord {
		t.Helper()
		r, err := s.AddFold(ctx, foldRecord(resident, level, from, through, fmt.Sprint("L", level)), 1)
		if err != nil {
			t.Fatalf("L%d [m%d] to [m%d]: %v", level, from, through, err)
		}
		return r
	}
	refused := func(name string, level int, from, through int64) {
		t.Helper()
		if _, err := s.AddFold(ctx, foldRecord(resident, level, from, through, "x"), 1); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for i := 0; i < 8; i += 2 {
		add(1, m[i], m[i+1])
	}
	refused("one child", 2, m[0], m[1])
	refused("ends inside a child", 2, m[0], m[2])
	refused("no child at the start", 2, m[1], m[3])
	refused("level 3 over level 1", 3, m[0], m[3])
	low := add(2, m[0], m[3])
	refused("overlapping merge", 2, m[2], m[5])
	high := add(2, m[4], m[7])
	refused("one level 2 child", 3, m[0], m[3])
	top := add(3, m[0], m[7])
	add(1, m[8], m[9])
	add(1, m[11], m[12])
	refused("gap between children", 2, m[8], m[12])
	for i := 13; i < 30; i++ {
		add(1, m[i], m[i])
	}
	refused("seventeen children", 2, m[13], m[29])
	sixteen := add(2, m[13], m[28])
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, want := range []SummaryRecord{low, high, top, sixteen} {
		if got, err := reopened.FoldAt(ctx, resident, want.Level, want.FromID); err != nil || got != want {
			t.Fatalf("reopened L%d %+v %v", want.Level, got, err)
		}
	}
	if got, err := reopened.FoldAt(ctx, resident, 1, m[0]); err != nil || got.Level != 1 || got.ThroughID != m[1] {
		t.Fatalf("level 1 at a shared start %+v %v", got, err)
	}
}

// Every fold lookup is an index search, never a scan of the summaries or
// messages of a conversation.
func TestFoldQueriesUseIndexes(t *testing.T) {
	s, _, resident, m, _ := foldStore(t, 4)
	for name, q := range map[string]struct {
		query string
		args  []any
		index string
	}{
		"start":   {foldAtQuery, []any{resident, 2, m[0]}, "summaries_tier"},
		"overlap": {foldOverlapQuery, []any{resident, 2, m[0], m[3]}, "summaries_tier"},
		"message": {foldMessageQuery, []any{resident, m[0]}, "PRIMARY KEY"},
		"next":    {nextMessageQuery, []any{resident, m[0]}, "messages_conversation_order"},
	} {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+q.query, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, q.index) || strings.Contains(text, "SCAN summaries") || strings.Contains(text, "SCAN messages") {
			t.Errorf("%s plan:\n%s", name, text)
		}
	}
}
