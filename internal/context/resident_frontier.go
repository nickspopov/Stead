package context

import (
	"context"
	"fmt"

	"github.com/nickspopov/stead/internal/store"
)

// productionLayout is the layout that background production advances: the
// contiguous prepared roots, each the highest-level record at
// its start, then the history after it. Production never folds the protected
// head, messages through head (0 for none); records made before it may cover
// it from the first message, or start right after the head they were made
// under, which may differ from head. Without records the history after head
// is active.
func (m *Manager) productionLayout(ctx context.Context, id string, head int64, x *residentIndex, tail int) (layout, error) {
	var roots []store.SummaryRecord
	for _, r := range x.folds {
		if len(roots) > 0 {
			prev := roots[len(roots)-1]
			if r.First <= prev.ThroughID {
				continue
			}
			if x.position(r.First) != x.position(prev.ThroughID)+1 {
				return layout{}, fmt.Errorf("resident fold %d leaves history uncovered before [m%d]", r.ID, r.First)
			}
		}
		roots = append(roots, store.SummaryRecord{ID: r.ID, Level: r.Level, FromID: r.First, ThroughID: r.Last, ConversationID: id})
	}
	through := head
	if len(roots) > 0 {
		through = roots[len(roots)-1].ThroughID
	}
	// A root overlapping the opening cannot be selected. Extending it
	// would make every future parent unusable as well. Keep its ownership
	// of the source range, but start new merges strictly after it.
	for len(roots) > 0 && roots[0].FromID <= head {
		roots = roots[1:]
	}
	l := layout{folds: roots, through: through}
	if tail <= 0 || x.rows[tail-1].id <= through {
		return l, nil
	}
	var err error
	l.active, err = m.state.TimedRange(ctx, id, through+1, x.rows[tail-1].id)
	return l, err
}

// produce makes one advance of l by the planner, from a prepared record or a
// call allowed by call. Under pressure, when no planned step applies, it
// merges the oldest run of two or more folds of the lowest level instead.
// It reports whether l changed.
func (w *writer) produce(ctx context.Context, l *layout, pressure bool, call func() (bool, error)) (bool, error) {
	acts := plan(*l, w.settings)
	changed, err := w.next(ctx, l, acts, call)
	if err != nil || changed || !pressure {
		return changed, err
	}
	a := merge(l.folds, 2, w.settings.FanIn())
	if a.level == 0 {
		return false, nil
	}
	return w.next(ctx, l, []action{a}, call)
}
