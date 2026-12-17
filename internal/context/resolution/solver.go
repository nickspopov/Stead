package resolution

import (
	"context"
	"errors"
	"math"
	"sort"
)

type candidate struct {
	l       *label
	folds   []span
	sc      Score
	carried bool
}

// Solve selects the cut to render.
func Solve(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	p, err := newProblem(in)
	if err != nil {
		return Result{}, err
	}
	minTokens, minMedia := p.minCut(false), p.minCut(true)
	diag := Diagnostics{Bounded: true, MinTokens: minTokens.tokens, MinMediaBytes: minMedia.media}
	switch {
	case minTokens.tokens > p.budget.MaxTokens:
		return p.single(minTokens, PathExhausted, diag), nil
	case p.mediaBinding && minMedia.media > p.budget.MaxMediaBytes:
		return p.single(minMedia, PathExhausted, diag), nil
	}
	hysteresis := p.prior != nil && p.search.AdoptEpsilon > 0
	if hysteresis && p.search.Certificate {
		cert, kept := p.certify()
		diag.Certificate = cert
		if kept != nil {
			diag.Candidates = 1
			diag.ApproximationBound = p.search.AdoptEpsilon
			return p.result(kept, kept, kept, PathCertificate, diag), nil
		}
	}
	s := &searcher{p: p, ctx: ctx}
	labels, err := s.run()
	diag.Labels, diag.MaxLabelsAtState = s.stats.labels, s.stats.maxAtState
	if errors.Is(err, errCeiling) {
		diag.Bounded = false
		switch {
		case p.fits(minTokens):
			return p.single(minTokens, PathCeiling, diag), nil
		case p.fits(minMedia):
			return p.single(minMedia, PathCeiling, diag), nil
		}
		return p.single(minTokens, PathExhausted, diag), nil
	}
	if err != nil {
		return Result{}, err
	}
	var env envelope
	for _, l := range labels {
		env.token, env.cont = math.Max(env.token, l.env.token), math.Max(env.cont, l.env.cont)
		env.fid, env.cache = math.Max(env.fid, l.env.fid), math.Max(env.cache, l.env.cache)
		diag.Bounded = diag.Bounded && !l.mediaCovered
	}
	diag.ApproximationBound = p.approximationBound(env)
	pool := labels
	for _, w := range []*label{minTokens, minMedia} {
		if p.fits(w) && !p.inPool(pool, w) {
			pool = append(pool, w)
		}
	}
	if len(pool) == 0 {
		return p.single(minTokens, PathExhausted, diag), nil
	}
	cands := p.score(pool)
	diag.Candidates = len(cands)
	best, selected, path := cands[0], cands[0], PathSearch
	var carried *candidate
	if p.prior != nil {
		for _, c := range cands {
			if c.carried {
				carried = c
				break
			}
		}
	}
	if hysteresis && carried != nil && carried != best && carried.sc.Total <= best.sc.Total+p.search.AdoptEpsilon {
		selected, path = carried, PathCarried
	}
	diag.CacheFloor, diag.ContinuityFloor = p.floors(cands)
	return p.result(selected, best, carried, path, diag), nil
}

func (p *problem) single(l *label, path Path, diag Diagnostics) Result {
	c := p.score([]*label{l})[0]
	r := p.result(c, c, nil, path, diag)
	r.Exhausted = path == PathExhausted
	return r
}

func (p *problem) result(selected, best, carried *candidate, path Path, diag Diagnostics) Result {
	diag.Path, diag.Selected, diag.Best = path, selected.sc, best.sc
	if carried != nil {
		sc := carried.sc
		diag.Carried = &sc
	}
	var units []Unit
	visit(selected.l.tr, func(it item) {
		if !it.isRun() {
			units = append(units, Unit{Summary: true, ID: p.nodes[it.sum].s.ID})
			return
		}
		for k := it.a; k <= it.b; k++ {
			units = append(units, Unit{ID: p.leaves[k].ID})
		}
	})
	return Result{Levels: p.levels(selected.l.tr), Units: units, Diagnostics: diag}
}

// walk renders the cut that selects the summaries sel accepts and expands
// the rest.
func (p *problem) walk(sel func(k int) bool) *label {
	var rec func(items []item, l *label) *label
	rec = func(items []item, l *label) *label {
		for _, it := range items {
			switch {
			case it.isRun():
				l = p.applyRun(l, it.a, it.b)
			case sel(it.sum):
				l = p.applySummary(l, it.sum)
			default:
				l = rec(p.nodes[it.sum].items, l)
			}
		}
		return l
	}
	return rec(p.roots, p.start())
}

// minCut is the cut with the fewest tokens or, with media, the fewest media
// bytes and then tokens; on a tie a summary is expanded.
func (p *problem) minCut(media bool) *label {
	type size struct {
		media  int64
		tokens int
	}
	less := func(a, b size) bool {
		if media && a.media != b.media {
			return a.media < b.media
		}
		return a.tokens < b.tokens
	}
	best := make([]size, len(p.nodes))
	selected := make([]bool, len(p.nodes))
	for k := len(p.nodes) - 1; k >= 0; k-- {
		nd := &p.nodes[k]
		var expanded size
		for _, it := range nd.items {
			if it.isRun() {
				expanded.tokens += p.pTok[it.b+1] - p.pTok[it.a]
				expanded.media += p.pMedia[it.b+1] - p.pMedia[it.a]
			} else {
				expanded.tokens += best[it.sum].tokens
				expanded.media += best[it.sum].media
			}
		}
		best[k] = expanded
		if own := (size{tokens: nd.s.RecallTokens}); nd.selectable && less(own, expanded) {
			best[k], selected[k] = own, true
		}
	}
	return p.walk(func(k int) bool { return selected[k] })
}

func (p *problem) inPool(pool []*label, l *label) bool {
	cut := p.folds(l.tr)
	for _, o := range pool {
		if o.tokens == l.tokens && p.compareCuts(p.folds(o.tr), cut) == 0 {
			return true
		}
	}
	return false
}

// carries reports whether a cut keeps every prior leaf as presented.
func (p *problem) carries(tr *trace) bool {
	kept := true
	visit(tr, func(it item) {
		if it.isRun() {
			kept = kept && p.pMoved[it.b+1] == p.pMoved[it.a]
		} else {
			kept = kept && p.keeps(it.sum)
		}
	})
	return kept
}

func (p *problem) churn(l *label) float64 {
	if !p.cache {
		return 0
	}
	recompute := l.tokens - p.budget.FixedTokens - l.cached - l.ext
	return math.Max(0, float64(recompute)) * p.price
}

func (p *problem) floors(cands []*candidate) (cache, continuity float64) {
	cache, continuity = math.Inf(1), math.Inf(1)
	for _, c := range cands {
		cache, continuity = math.Min(cache, c.sc.CacheChurn), math.Min(continuity, c.sc.Continuity)
	}
	return cache, continuity
}

// score prices a pool, the cache and continuity excess measured from the
// pool's floors, and sorts it by total, tokens and signature.
func (p *problem) score(pool []*label) []*candidate {
	cands := make([]*candidate, len(pool))
	for i, l := range pool {
		cands[i] = &candidate{l: l, folds: p.folds(l.tr), carried: p.prior != nil && p.carries(l.tr), sc: Score{
			Tokens: l.tokens, MediaBytes: l.media, Fidelity: l.fid, Continuity: l.cont, CacheChurn: p.churn(l),
			Budget: budgetPenalty(float64(l.tokens), p.budget.MaxTokens, p.pol),
		}}
	}
	cacheFloor, continuityFloor := p.floors(cands)
	pol := p.pol
	for _, c := range cands {
		c.sc.CacheCost = quadratic(math.Max(0, c.sc.CacheChurn-cacheFloor), pol.CacheScale, pol.CacheLambda)
		c.sc.ContinuityCost = pol.ContinuityMultiplier *
			quadratic(math.Max(0, c.sc.Continuity-continuityFloor), pol.ContinuityScale, pol.ContinuityLambda)
		c.sc.Total = c.sc.Fidelity + c.sc.Budget + c.sc.CacheCost + c.sc.ContinuityCost
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.sc.Total != b.sc.Total {
			return a.sc.Total < b.sc.Total
		}
		if a.sc.Tokens != b.sc.Tokens {
			return a.sc.Tokens < b.sc.Tokens
		}
		return p.compareCuts(a.folds, b.folds) < 0
	})
	return cands
}

// approximationBound is how far the selection's score may be from the best
// pruned path's, from the label envelopes, the steepest slope of each term
// and the adoption epsilon.
func (p *problem) approximationBound(env envelope) float64 {
	pol, w := p.pol, float64(p.budget.MaxTokens)
	low, high := pol.BudgetLowRatio*w, pol.BudgetHighRatio*w
	budgetSlope := 0.0
	if low > 0 {
		budgetSlope = 2 * pol.BudgetUnderLambda / low
	}
	if w > high {
		budgetSlope = math.Max(budgetSlope, 2*pol.BudgetOverLambda/(w-high))
	}
	price := math.Max(0, pol.CacheWritePrice-pol.CacheReadPrice)
	cacheSlope := 2 * pol.CacheLambda * w * price / (pol.CacheScale * pol.CacheScale)
	deepest := make([]int, len(p.leaves))
	for _, nd := range p.nodes {
		for i := nd.a; i <= nd.b; i++ {
			deepest[i] = max(deepest[i], nd.s.Level)
		}
	}
	maxContinuity := 0.0
	for i, l := range p.leaves {
		prev := max(0, p.prevLevel[i])
		maxContinuity += float64(l.Tokens) * math.Max(1, math.Abs(float64(deepest[i]-prev)))
	}
	continuitySlope := 2 * pol.ContinuityLambda * maxContinuity / (pol.ContinuityScale * pol.ContinuityScale)
	hysteresis := 0.0
	if p.prior != nil {
		hysteresis = p.search.AdoptEpsilon
	}
	return env.fid + budgetSlope*env.token + cacheSlope*(env.token+env.cache)*price +
		pol.ContinuityMultiplier*continuitySlope*env.cont + hysteresis
}
