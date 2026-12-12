package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

// MemoryStats is the Memory Insights payload. The store fills TrackingSince,
// Days and the Entries of paths with recorded reads; the engine sets
// Revision and Total and merges the current notes from Git.
type MemoryStats struct {
	Revision      string       `json:"revision"`
	TrackingSince int64        `json:"tracking_since"`
	Days          []MemoryDay  `json:"days"`
	Entries       []MemoryStat `json:"entries"`
	Total         int          `json:"total"`
}

type MemoryDay struct {
	Date  string `json:"date"`
	Reads int64  `json:"reads"`
}

type MemoryStat struct {
	Path         string `json:"path"`
	Reads        int64  `json:"reads"`
	Reads7d      int64  `json:"reads_7d"`
	Reads30d     int64  `json:"reads_30d"`
	LastRead     int64  `json:"last_read,omitempty"`
	LastEdited   int64  `json:"last_edited,omitempty"`
	AlwaysLoaded bool   `json:"always_loaded"`
}

const (
	memoryStatsDays        = 30
	memoryTrackingSinceKey = "memory_reads.tracking_since"
	memoryReadsSchema      = `
CREATE TABLE IF NOT EXISTS memory_reads (
    path TEXT NOT NULL,
    day TEXT NOT NULL,
    reads INTEGER NOT NULL,
    last_read INTEGER NOT NULL,
    PRIMARY KEY(path, day)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS memory_reads_day ON memory_reads(day);`
)

// Tracking starts the first time a store is opened by a version that counts
// reads; reads before that were never recorded.
func ensureMemoryReads(tx *sql.Tx, now time.Time) error {
	if _, err := tx.Exec(memoryReadsSchema); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT OR IGNORE INTO state(key,value) VALUES (?,?)`, memoryTrackingSinceKey, strconv.FormatInt(now.Unix(), 10))
	return err
}

func memoryDay(t time.Time) string {
	return t.UTC().Format(time.DateOnly)
}

// RecordMemoryRead counts one successful explicit read of path in the UTC day of at.
func (s *Store) RecordMemoryRead(ctx context.Context, path string, at time.Time) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO memory_reads(path,day,reads,last_read) VALUES (?,?,1,?)
ON CONFLICT(path,day) DO UPDATE SET reads=reads+1, last_read=max(last_read,excluded.last_read)`, path, memoryDay(at), at.Unix())
	if err != nil {
		return fmt.Errorf("record memory read: %w", err)
	}
	return nil
}

// MemoryReadStats aggregates the recorded reads: the 30 calendar days up to
// and including now's UTC day in ascending order, zero filled, and one entry
// per path ever read, in path order. Windows count whole UTC days.
func (s *Store) MemoryReadStats(ctx context.Context, now time.Time) (MemoryStats, error) {
	stats := MemoryStats{Days: make([]MemoryDay, memoryStatsDays), Entries: []MemoryStat{}}
	today := now.UTC()
	for i := range stats.Days {
		stats.Days[i].Date = memoryDay(today.AddDate(0, 0, i-memoryStatsDays+1))
	}
	from30, from7, to := stats.Days[0].Date, stats.Days[memoryStatsDays-7].Date, stats.Days[memoryStatsDays-1].Date
	// One transaction gives the chart and the entries the same snapshot.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	defer tx.Rollback()
	var since string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM state WHERE key=?`, memoryTrackingSinceKey).Scan(&since); err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	if stats.TrackingSince, err = strconv.ParseInt(since, 10, 64); err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: tracking start: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT day,sum(reads) FROM memory_reads WHERE day BETWEEN ? AND ? GROUP BY day`, from30, to)
	if err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	defer rows.Close()
	index := make(map[string]int, memoryStatsDays)
	for i, day := range stats.Days {
		index[day.Date] = i
	}
	for rows.Next() {
		var day string
		var reads int64
		if err := rows.Scan(&day, &reads); err != nil {
			return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
		}
		stats.Days[index[day]].Reads = reads
	}
	if err := rows.Err(); err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `SELECT path,sum(reads),
    sum(CASE WHEN day BETWEEN ? AND ? THEN reads ELSE 0 END),
    sum(CASE WHEN day BETWEEN ? AND ? THEN reads ELSE 0 END),
    max(last_read)
FROM memory_reads GROUP BY path ORDER BY path`, from7, to, from30, to)
	if err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var entry MemoryStat
		if err := rows.Scan(&entry.Path, &entry.Reads, &entry.Reads7d, &entry.Reads30d, &entry.LastRead); err != nil {
			return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
		}
		stats.Entries = append(stats.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return MemoryStats{}, fmt.Errorf("memory read stats: %w", err)
	}
	return stats, nil
}
