package resolution

import "math"

// familyCap bounds the cuts that keep the prior presentation; past it the
// certificate declines and the search decides.
const familyCap = 256

// family lists the cuts that keep every prior leaf as presented, each as the
// summaries it selects; ok is false past familyCap.
func (p *problem) family() (cuts [][]int, ok bool) {
	memo := map[int][][]int{}
	var ofItem func(it item) ([][]int, bool)
	combine := func(items []item) ([][]int, bool) {
		combos := [][]int{{}}
		for _, it := range items {
			c, ok := ofItem(it)
			if !ok {
				return nil, false
			}
			if len(c) == 0 {
				return nil, true
			}
			if len(c) == 1 && len(c[0]) == 0 {
				continue
			}
			next := make([][]int, 0, len(combos)*len(c))
			for _, prefix := range combos {
				for _, suffix := range c {
					next = append(next, append(append(make([]int, 0, len(prefix)+len(suffix)), prefix...), suffix...))
					if len(next) > familyCap {
						return nil, false
					}
				}
			}
			combos = next
		}
		return combos, true
	}
	ofItem = func(it item) ([][]int, bool) {
		if it.isRun() {
			if p.pMoved[it.b+1] != p.pMoved[it.a] {
				return nil, true
			}
			return [][]int{{}}, true
		}
		if c, seen := memo[it.sum]; seen {
			return c, c != nil
		}
		nd := &p.nodes[it.sum]
		var out [][]int
		if p.keeps(it.sum) {
			out = append(out, []int{it.sum})
		}
		expanded, ok := combine(nd.items)
		if ok {
			out = append(out, expanded...)
		}
		if !ok || len(out) > familyCap {
			memo[it.sum] = nil
			return nil, false
		}
		if out == nil {
			out = [][]int{}
		}
		memo[it.sum] = out
		return out, true
	}
	return combine(p.roots)
}

// keeps reports whether selecting summary k keeps its prior leaves as
// presented.
func (p *problem) keeps(k int) bool {
	return p.nodes[k].keeps
}

// certify tries to prove that the best cut keeping the prior presentation
// scores within the adoption epsilon of every cut: fidelity and budget of
// any cut are bounded below by a tangent to the convex budget term, solved
// exactly over the forest, and both the cache and continuity excess of the
// kept cut are zero. It returns the kept cut when the proof holds.
func (p *problem) certify() (*Certificate, *candidate) {
	cuts, ok := p.family()
	if !ok || len(cuts) == 0 {
		return nil, nil
	}
	var pool []*label
	for _, cut := range cuts {
		set := map[int]bool{}
		for _, k := range cut {
			set[k] = true
		}
		if l := p.walk(func(k int) bool { return set[k] }); p.fits(l) {
			pool = append(pool, l)
		}
	}
	if len(pool) == 0 {
		return nil, nil
	}
	cands := p.score(pool)
	for _, c := range cands {
		if c.sc.CacheChurn != 0 {
			return nil, nil
		}
	}
	kept := cands[0]
	if kept.sc.Continuity != 0 {
		return nil, nil
	}
	pol, w := p.pol, float64(p.budget.MaxTokens)
	low, high := pol.BudgetLowRatio*w, pol.BudgetHighRatio*w
	underScale, overScale := positive(low), positive(w-high)
	cost := make([]float64, len(p.nodes))
	tokens := make([]float64, len(p.nodes))
	cert := &Certificate{CarriedScore: kept.sc.Total, LowerBound: math.Inf(-1)}
	left, right, tangent := 0.0, w, float64(kept.sc.Tokens)
	for pass := 1; pass <= 32; pass++ {
		cert.Passes = pass
		slope := 0.0
		if tangent < low {
			slope = -2 * pol.BudgetUnderLambda * (low - tangent) / (underScale * underScale)
		} else if tangent > high {
			slope = 2 * pol.BudgetOverLambda * (tangent - high) / (overScale * overScale)
		}
		magnitude := 1.0
		sumItems := func(items []item) (float64, float64) {
			c, t := 0.0, 0.0
			for _, it := range items {
				if it.isRun() {
					rt := float64(p.pTok[it.b+1] - p.pTok[it.a])
					c += slope * rt
					t += rt
					magnitude += math.Abs(slope * rt)
				} else {
					c += cost[it.sum]
					t += tokens[it.sum]
				}
			}
			return c, t
		}
		for k := len(p.nodes) - 1; k >= 0; k-- {
			nd := &p.nodes[k]
			expanded, expandedTokens := sumItems(nd.items)
			cost[k], tokens[k] = expanded, expandedTokens
			if nd.selectable {
				recall := float64(nd.s.RecallTokens)
				if selected := nd.fid + slope*recall; selected < expanded {
					cost[k], tokens[k] = selected, recall
				}
				magnitude += math.Abs(nd.fid) + math.Abs(slope*recall)
			}
		}
		linear, linearTokens := sumItems(p.roots)
		fixed := float64(p.budget.FixedTokens)
		linear += slope * fixed
		linearTokens += fixed
		intercept := budgetPenalty(tangent, p.budget.MaxTokens, pol) - slope*tangent
		roundoff := 64 * 2.220446049250313e-16 * float64(len(p.nodes)+len(p.leaves)+1) *
			(magnitude + math.Abs(linear) + math.Abs(intercept) + math.Abs(kept.sc.Total))
		if bound := linear + intercept - roundoff; !math.IsInf(bound, 0) && !math.IsNaN(bound) {
			cert.LowerBound = math.Max(cert.LowerBound, bound)
		}
		if kept.sc.Total-cert.LowerBound <= p.search.AdoptEpsilon {
			cert.Passed = true
			return cert, kept
		}
		if linearTokens > tangent {
			left = tangent
		} else {
			right = tangent
		}
		next := (left + right) / 2
		if next == tangent {
			break
		}
		tangent = next
	}
	return cert, nil
}
