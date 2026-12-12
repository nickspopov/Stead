package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestMemoryReadStatsTrackingStartsAtUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a store written by a version without read tracking.
	if _, err = s.db.Exec(`DROP TABLE memory_reads; DELETE FROM state WHERE key=?`, memoryTrackingSinceKey); err != nil {
		t.Fatal(err)
	}
	s.Close()
	before := time.Now().Unix()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	after := time.Now().Unix()
	stats, err := s.MemoryReadStats(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	since := stats.TrackingSince
	if since < before || since > after || len(stats.Entries) != 0 {
		t.Fatalf("tracking_since=%d want [%d,%d], entries=%v", since, before, after, stats.Entries)
	}
	if err = s.RecordMemoryRead(ctx, "MEMORY.md", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Give the existing tracking start a value distinct from the reopen time.
	since -= 86400
	if _, err = s.db.Exec(`UPDATE state SET value=? WHERE key=?`, since, memoryTrackingSinceKey); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if stats, err = s.MemoryReadStats(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if stats.TrackingSince != since || len(stats.Entries) != 1 || stats.Entries[0].Reads != 1 {
		t.Fatalf("after restart: %+v, want tracking_since %d and one read", stats, since)
	}
}

func TestMemoryReadStatsWindows(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 3, 31, 9, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	cet := time.FixedZone("CET", 3600)
	for _, read := range []struct {
		path string
		at   time.Time
	}{
		{"a.md", now},
		{"a.md", now.Add(-time.Hour)}, // duplicate day, older read last
		{"a.md", time.Date(2026, 3, 25, 0, 30, 0, 0, cet)},     // UTC day 2026-03-24, outside 7 days
		{"a.md", time.Date(2026, 3, 25, 0, 0, 0, 0, time.UTC)}, // first day of the 7-day window
		{"b.md", day(29)},   // first day of the 30-day window
		{"b.md", day(30)},   // outside all windows
		{"gone.md", day(1)}, // deleted notes still count in the chart
	} {
		if err := s.RecordMemoryRead(ctx, read.path, read.at); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.MemoryReadStats(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Days) != 30 || stats.Days[0].Date != "2026-03-02" || stats.Days[29].Date != "2026-03-31" {
		t.Fatalf("days=%+v", stats.Days)
	}
	want := map[string]int64{"2026-03-31": 2, "2026-03-30": 1, "2026-03-25": 1, "2026-03-24": 1, "2026-03-02": 1}
	var sum int64
	for i, d := range stats.Days {
		if i > 0 && d.Date <= stats.Days[i-1].Date {
			t.Fatalf("days not ascending: %+v", stats.Days)
		}
		if d.Reads != want[d.Date] {
			t.Fatalf("day %s reads=%d want %d", d.Date, d.Reads, want[d.Date])
		}
		sum += d.Reads
	}
	if sum != 6 {
		t.Fatalf("chart total=%d want 6", sum)
	}
	wantEntries := []MemoryStat{
		{Path: "a.md", Reads: 4, Reads7d: 3, Reads30d: 4, LastRead: now.Unix()},
		{Path: "b.md", Reads: 2, Reads7d: 0, Reads30d: 1, LastRead: day(29).Unix()},
		{Path: "gone.md", Reads: 1, Reads7d: 1, Reads30d: 1, LastRead: day(1).Unix()},
	}
	if len(stats.Entries) != len(wantEntries) {
		t.Fatalf("entries=%+v", stats.Entries)
	}
	for i, entry := range stats.Entries {
		if entry != wantEntries[i] {
			t.Fatalf("entry %d=%+v want %+v", i, entry, wantEntries[i])
		}
	}
}

func TestRecordMemoryReadConcurrent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.RecordMemoryRead(ctx, "a.md", now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	stats, err := s.MemoryReadStats(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Entries) != 1 || stats.Entries[0].Reads != 20 || stats.Days[29].Reads != 20 {
		t.Fatalf("stats=%+v", stats)
	}
}
