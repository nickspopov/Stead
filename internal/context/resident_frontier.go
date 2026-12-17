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
	var openingEnd int64
	for len(roots) > 0 && roots[0].FromID <= head {
		openingEnd = roots[0].ThroughID
		roots = roots[1:]
	}
	l := layout{folds: roots, through: through}
	// An older root can straddle the opening. Its eligible children are
	// useful author context, but cannot be merged again under a new parent.
	if openingEnd > head {
		covered := head
		for _, s := range x.folds {
			if s.First > openingEnd {
				break
			}
			if s.First > covered && s.Last <= openingEnd {
				l.openingChildren = append(l.openingChildren, store.SummaryRecord{ID: s.ID, FromID: s.First, ThroughID: s.Last, Level: s.Level})
				covered = s.Last
			}
		}
	}
	if tail <= 0 || x.rows[tail-1].id <= through {
		return l, nil
	}
	for i := len(x.rows) - 1; i >= 0; i-- {
		if x.rows[i].request {
			l.request = x.rows[i].id
			break
		}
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
	acts, err := productionPlan(*l, w.settings, !pressure, w.emergency)
	if err != nil || len(acts) == 0 {
		return false, err
	}
	// Make the opening a separate leaf only once actual production starts.
	// It stays raw and never consumes a slot in a subsequent merge.
	if w.opening {
		rows, err := w.m.state.TimedRange(ctx, w.id, 0, w.head)
		if err != nil {
			return false, err
		}
		if len(rows) == 0 || rows[len(rows)-1].ID != w.head {
			return false, fmt.Errorf("missing opening through [m%d]", w.head)
		}
		first := layout{active: rows}
		changed, err := w.next(ctx, &first, []action{{level: 1, end: len(rows)}}, call)
		if err != nil || !changed {
			return false, err
		}
		if first.through != w.head {
			return false, fmt.Errorf("opening boundary changed during preparation")
		}
		w.opening = false
		return true, nil
	}
	return w.next(ctx, l, acts, call)
}
