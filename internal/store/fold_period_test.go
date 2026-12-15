package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// periodStore returns a Resident with eight messages a day apart from
// 2026-03-01T12:00Z, the last of unknown time, its folds A [m0,m1],
// B [m2,m3], C [m4,m5], D = L2 of A and B, E [m6,m7] and a level 0 summary.
func periodStore(t *testing.T) (*Store, string, []int64, map[string]int64) {
	t.Helper()
	ctx := context.Background()
	s, _ := openTestStore(t)
	resident, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m []int64
	day := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range 8 {
		ids, err := s.AppendBatch(ctx, resident, []Message{{Role: "user", Text: fmt.Sprint("m", i)}})
		if err != nil {
			t.Fatal(err)
		}
		m = append(m, ids[0])
		if _, err = s.db.Exec("UPDATE messages SET created_ns=? WHERE id=?", day.AddDate(0, 0, i).UnixNano(), ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	execTestSQL(t, s, fmt.Sprintf("UPDATE messages SET created_ns=NULL WHERE id=%d", m[7]))
	folds := map[string]int64{}
	for _, f := range []struct {
		name          string
		level         int
		from, through int64
	}{{"A", 1, m[0], m[1]}, {"B", 1, m[2], m[3]}, {"C", 1, m[4], m[5]}, {"D", 2, m[0], m[3]}, {"E", 1, m[6], m[7]}} {
		r, err := s.AddFold(ctx, SummaryRecord{ConversationID: resident, FromID: f.from, ThroughID: f.through, Text: f.name + strings.Repeat(".", 1500), Model: "p/m", CreatedNS: 1, Level: f.level}, 1)
		if err != nil {
			t.Fatal(err)
		}
		folds[f.name] = r.ID
	}
	if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: resident, FromID: m[0], ThroughID: m[7], Text: "cumulative", CreatedNS: 1}, nil); err != nil {
		t.Fatal(err)
	}
	return s, resident, m, folds
}

func TestFoldPeriodFiltersBySourceTimeAndLevel(t *testing.T) {
	ctx := context.Background()
	s, resident, m, folds := periodStore(t)
	at := func(day int) int64 { return time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC).UnixNano() }
	for _, c := range []struct {
		name   string
		period SummaryPeriod
		want   []string
	}{
		{"overlap", SummaryPeriod{SinceNS: at(3), UntilNS: at(5)}, []string{"B", "D"}},
		{"until is exclusive", SummaryPeriod{UntilNS: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC).UnixNano()}, nil},
		{"since excludes an unknown end", SummaryPeriod{SinceNS: at(6)}, []string{"C"}},
		{"level", SummaryPeriod{Level: 2}, []string{"D"}},
		{"folds only", SummaryPeriod{Level: 1}, []string{"A", "B", "C", "E"}},
	} {
		page, err := s.FoldPeriod(ctx, resident, c.period, 0, 0, MaxRecallBytes)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, v := range page.Summaries {
			got = append(got, v.Text[:1])
			if v.ID != folds[v.Text[:1]] || v.Model != "p/m" {
				t.Fatalf("%s: view %+v", c.name, v.SummaryRecord)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) || page.Next != nil {
			t.Fatalf("%s: got %v next %+v, want %v", c.name, got, page.Next, c.want)
		}
		if page.FoldedThrough == nil || page.FoldedThrough.MessageID != m[7] || page.FoldedThrough.At != nil {
			t.Fatalf("%s: folded_through %+v", c.name, page.FoldedThrough)
		}
	}
	page, err := s.FoldPeriod(ctx, resident, SummaryPeriod{Level: 1}, folds["E"], 0, MaxRecallBytes)
	if err != nil || len(page.Summaries) != 1 {
		t.Fatalf("E: %+v %v", page, err)
	}
	if e := page.Summaries[0]; e.FromAt == nil || *e.FromAt != "2026-03-07T12:00:00Z" || e.ThroughAt != nil {
		t.Fatalf("E source times %v %v", e.FromAt, e.ThroughAt)
	}
	if data, _ := json.Marshal(page.Summaries[0]); !strings.Contains(string(data), `"through_at":null`) {
		t.Fatalf("unknown time not explicit: %s", data)
	}
	plain, err := s.Summaries(ctx, resident, 0, 0, MaxRecallBytes)
	if err != nil || len(plain.Summaries) != 6 || plain.Summaries[5].Level != 0 || *plain.Summaries[0].ThroughAt != "2026-03-02T12:00:00Z" {
		t.Fatalf("plain listing %+v %v", plain, err)
	}
	empty := conversation(t, s)
	if page, err := s.FoldPeriod(ctx, empty, SummaryPeriod{Level: 1}, 0, 0, MaxRecallBytes); err != nil || len(page.Summaries) != 0 || page.FoldedThrough != nil {
		t.Fatalf("no folds: %+v %v", page, err)
	}
	for _, bad := range []SummaryPeriod{{SinceNS: at(5), UntilNS: at(5)}, {Level: -1}, {SinceNS: -1}} {
		if _, err := s.FoldPeriod(ctx, resident, bad, 0, 0, MaxRecallBytes); err == nil {
			t.Fatalf("invalid period %+v accepted", bad)
		}
	}
}

// A period pages within max_bytes, cuts a large fold by offset, and its
// cursor carries the filters.
func TestFoldPeriodPagesKeepFilters(t *testing.T) {
	ctx := context.Background()
	s, resident, _, _ := periodStore(t)
	period := SummaryPeriod{SinceNS: time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC).UnixNano(), UntilNS: time.Date(2026, 3, 6, 0, 0, 0, 1, time.UTC).UnixNano(), Level: 1}
	var whole []string
	var from int64
	offset, pages := 0, 0
	for ; ; pages++ {
		page, err := s.FoldPeriod(ctx, resident, period, from, offset, MinRecallBytes)
		if err != nil || pages > 20 {
			t.Fatalf("page %d: %v", pages, err)
		}
		if data, _ := json.Marshal(page); len(data) > MinRecallBytes {
			t.Fatalf("page %d encodes to %d bytes", pages, len(data))
		}
		for _, v := range page.Summaries {
			if v.TextOffset == 0 {
				whole = append(whole, "")
			}
			whole[len(whole)-1] += v.Text
		}
		if page.Next == nil {
			break
		}
		if page.Next.Conversation != resident || page.Next.MaxBytes != MinRecallBytes || page.Next.Since != "2026-03-02T00:00:00Z" || page.Next.Until != "2026-03-06T00:00:00.000000001Z" || page.Next.Level != 1 {
			t.Fatalf("cursor lost the filters: %+v", page.Next)
		}
		from, offset = page.Next.From, page.Next.Offset
	}
	if len(whole) != 3 || whole[0][:1] != "A" || whole[2][:1] != "C" || len(whole[1]) != 1501 || pages < 2 {
		t.Fatalf("pages %d reassembled %d folds", pages, len(whole))
	}
}
