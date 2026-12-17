package context

import (
	"github.com/nickspopov/stead/internal/store"
)

// maxSpeculativeL1 bounds the unmerged level 1 roots background production
// leaves: at the bound it writes no further L1 until merges catch up.
const maxSpeculativeL1 = 36

// segmentWeight is a message's size as segments measure it: UTF-16 code
// units of its text, and of a call's arguments plus 20 for the call, a token
// per four rounded up. Media, provider data and host notes do not count.
func segmentWeight(msg store.Message) int {
	weight := (utf16Len(msg.Text) + 3) / 4
	if msg.Arguments != "" {
		weight += (utf16Len(msg.Arguments)+3)/4 + 20
	}
	return weight
}

// segmentEnd returns the end of the first segment of candidate: complete
// groups from its start until their weight reaches target and they hold at
// least four messages; full reports that it closed so. Otherwise end covers
// the complete groups before the first incomplete one, or all of them.
func segmentEnd(candidate []store.Message, target int) (end int, full bool, err error) {
	parts, err := groups(candidate)
	if err != nil {
		return 0, false, err
	}
	weight := 0
	for _, g := range parts {
		if !g.complete {
			break
		}
		for _, msg := range candidate[g.start:g.end] {
			weight += segmentWeight(msg)
		}
		end = g.end
		if weight >= target && end >= 4 {
			return end, true, nil
		}
	}
	return end, false, nil
}

// productionPlan returns the changes to l to try in order; l.active holds
// only the foldable closed history. A level 1 fold takes its oldest closed
// segment; background production holds it back until a second segment has closed after it, and
// stops at maxSpeculativeL1 unmerged L1s. Merges follow, oldest first. In the
// foreground, when neither applies, it merges the oldest run of two or more
// records of the lowest level and then folds the unclosed segment.
func productionPlan(l layout, settings store.ResidentSettings, background, emergency bool) ([]action, error) {
	end, full, err := segmentEnd(l.active, settings.SegmentTokens)
	if err != nil {
		return nil, err
	}
	var out []action
	if full && background {
		unmerged := 0
		for _, f := range l.folds {
			if f.Level == 1 {
				unmerged++
			}
		}
		_, second, err := segmentEnd(l.active[end:], settings.SegmentTokens)
		if err != nil {
			return nil, err
		}
		full = second && unmerged < maxSpeculativeL1
	}
	// Do not permanently bind other exchanges to the protected request.
	// Background work waits at this seam; foreground relief may close
	// the preceding groups or the request's own group separately.
	if l.request != 0 && end > 0 && l.active[0].ID <= l.request && l.request <= l.active[end-1].ID {
		parts, err := groups(l.active[:end])
		if err != nil {
			return nil, err
		}
		for _, g := range parts {
			if l.active[g.end-1].ID >= l.request {
				end = g.start
				if end == 0 {
					end = g.end
				}
				break
			}
		}
		full = false
	}
	if full {
		out = append(out, action{level: 1, end: end})
	}
	out = append(out, merges(l.folds, settings.FanIn())...)
	if full || background || !emergency {
		return out, nil
	}
	if a := merge(l.folds, 2, settings.FanIn()); len(out) == 0 && a.level != 0 {
		out = append(out, a)
	}
	if end > 0 {
		out = append(out, action{level: 1, end: end})
	}
	return out, nil
}

// merges returns the merges of each run of same-level records, oldest
// first. A run followed by no record of a higher level can still grow: it
// merges k at a time and leaves the rest waiting, never a single record
// behind a merge. Any other run is stranded and merges whole from two, in
// groups of near-equal size up to k.
func merges(folds []store.SummaryRecord, k int) []action {
	var out []action
	for i := 0; i < len(folds); {
		level := folds[i].Level
		j := i + 1
		for j < len(folds) && folds[j].Level == level {
			j++
		}
		newest := true
		for _, f := range folds[j:] {
			if f.Level > level {
				newest = false
				break
			}
		}
		for at := i; ; {
			n, size := j-at, 0
			switch {
			case newest && n == k+1 && k > 2:
				size = k - 1
			case newest && n >= k:
				size = k
			case !newest && n >= 2:
				groups := (n + k - 1) / k
				if n < 2*groups {
					groups = n / 2
				}
				size = min(k, (n+groups-1)/groups)
			}
			if size == 0 {
				break
			}
			out = append(out, action{level: level + 1, first: at, count: size})
			at += size
		}
		i = j
	}
	return out
}
