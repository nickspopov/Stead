package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// MemoryStats pins the file set to Git but reads live, per-profile usage from SQLite.
func (e *Engine) MemoryStats(ctx context.Context, revision string) (store.MemoryStats, error) {
	if e.Memory == nil || e.Store == nil {
		return store.MemoryStats{}, errors.New("memory stats unavailable")
	}
	if revision == "" {
		snapshot, err := e.Memory.Snapshot(ctx)
		if err != nil {
			return store.MemoryStats{}, err
		}
		revision = snapshot.Revision
	}
	files, err := e.Memory.FileEditsAt(ctx, revision)
	if err != nil {
		return store.MemoryStats{}, err
	}
	stats, err := e.Store.MemoryReadStats(ctx, time.Now())
	if err != nil {
		return store.MemoryStats{}, err
	}
	reads := make(map[string]store.MemoryStat, len(stats.Entries))
	for _, s := range stats.Entries {
		reads[s.Path] = s
	}
	stats.Revision = revision
	stats.Total = len(files)
	stats.Entries = make([]store.MemoryStat, 0, len(files))
	for path, edited := range files {
		s := reads[path]
		s.Path, s.LastEdited, s.AlwaysLoaded = path, edited, !strings.Contains(path, "/")
		stats.Entries = append(stats.Entries, s)
	}
	slices.SortFunc(stats.Entries, func(a, b store.MemoryStat) int { return strings.Compare(a.Path, b.Path) })
	return stats, nil
}

func (e *Engine) memoryStatsCapability(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var args struct {
		Offset int `json:"offset"`
		Limit  int `json:"limit"`
	}
	args.Limit = 100
	if err := strictHarnessJSON(raw, &args); err != nil {
		return nil, argumentError{err}
	}
	if args.Offset < 0 || args.Limit < 1 || args.Limit > 100 {
		return nil, errors.New("memory.stats: offset must be nonnegative and limit must be 1..100")
	}
	revision := ""
	if pin, ok := ctx.Value(memoryPinKey{}).(*memoryPin); ok {
		revision = pin.get().Revision()
	}
	stats, err := e.MemoryStats(ctx, revision)
	if err != nil {
		return nil, err
	}
	start := min(args.Offset, len(stats.Entries))
	stats.Entries = stats.Entries[start:min(start+args.Limit, len(stats.Entries))]
	return json.Marshal(stats)
}
