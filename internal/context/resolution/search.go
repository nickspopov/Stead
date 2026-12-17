package resolution

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
)

var errCeiling = errors.New("resolution: label ceiling")

// envelope is how much worse a retained label may be, per term, than a
// pruned path it stands in for.
type envelope struct{ token, cont, fid, cache float64 }

func (e envelope) plus(o envelope) envelope {
	return envelope{e.token + o.token, e.cont + o.cont, e.fid + o.fid, e.cache + o.cache}
}

// trace is a cut as a chain of steps, oldest first when read from the root:
// a selected summary, a raw run, or a subtree's own chain (sub).
type trace struct {
	parent *trace
	it     item
	sub    *trace
}

// visit calls fn on every step of tr in chronological order.
func visit(tr *trace, fn func(item)) {
	var chain []*trace
	stack := []*trace{tr}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if t == nil {
			continue
		}
		if t.sub != nil {
			// The sub chain is newer than t.parent's: read it first, from
			// the newest end, and let the parent follow.
			stack = append(stack, t.parent, t.sub)
			continue
		}
		chain = append(chain, t)
		stack = append(stack, t.parent)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		fn(chain[i].it)
	}
}

// label is a partial cut. Inside a subtree's own set its sums start from
// zero; composing it onto a prefix adds them.
type label struct {
	tokens       int
	ext          int // tokens new since the prior presentation
	media        int64
	cont, fid    float64
	intact       bool // every unit so far matches the cached request
	matched      int
	cachedUnits  int // the last marker matched, -1 for none in a subtree's own set
	cached       int // message tokens that marker caches
	tr           *trace
	env          envelope
	mediaCovered bool // a pruned path was covered by a label with more media
}

type searchStats struct {
	labels, maxAtState int
}

type searcher struct {
	p      *problem
	ctx    context.Context
	stats  searchStats
	broken map[int][]*label
	intact map[[2]int][]*label
}

func (p *problem) start() *label {
	return &label{tokens: p.budget.FixedTokens, intact: p.cache}
}

func (p *problem) emitUnit(l *label, u Unit) {
	if !l.intact {
		return
	}
	if l.matched < len(p.cacheUnits) && p.cacheUnits[l.matched] == u {
		l.matched++
		if p.marker[l.matched] {
			l.cached = p.markerOffset[l.matched]
			l.cachedUnits = l.matched
		}
		return
	}
	l.intact = false
}

func (p *problem) applyRun(l *label, a, b int) *label {
	next := *l
	if l.tr != nil && l.tr.sub == nil && l.tr.it.isRun() && l.tr.it.b == a-1 {
		next.tr = &trace{parent: l.tr.parent, it: item{-1, l.tr.it.a, b}}
	} else {
		next.tr = &trace{parent: l.tr, it: item{-1, a, b}}
	}
	for i := a; i <= b && next.intact; i++ {
		p.emitUnit(&next, Unit{ID: p.leaves[i].ID})
	}
	next.tokens += p.pTok[b+1] - p.pTok[a]
	next.media += p.pMedia[b+1] - p.pMedia[a]
	next.cont += p.pCont[b+1] - p.pCont[a]
	next.ext += p.pExt[b+1] - p.pExt[a]
	return &next
}

func (p *problem) applySummary(l *label, k int) *label {
	nd := &p.nodes[k]
	next := *l
	next.tr = &trace{parent: l.tr, it: item{sum: k}}
	next.tokens += nd.s.RecallTokens
	p.emitUnit(&next, Unit{Summary: true, ID: nd.s.ID})
	next.fid += nd.fid
	next.cont += nd.cont
	next.ext += nd.ext
	return &next
}

// compose adds a subtree's own label d to the prefix l that entered it.
func compose(l, d *label) *label {
	next := *l
	next.tokens += d.tokens
	next.ext += d.ext
	next.media += d.media
	next.cont += d.cont
	next.fid += d.fid
	next.env = l.env.plus(d.env)
	next.mediaCovered = l.mediaCovered || d.mediaCovered
	if l.intact {
		next.intact, next.matched = d.intact, d.matched
		if d.cachedUnits >= 0 {
			next.cached, next.cachedUnits = d.cached, d.cachedUnits
		}
	}
	if d.tr != nil {
		next.tr = &trace{parent: l.tr, sub: d.tr}
	}
	return &next
}

func (p *problem) fits(l *label) bool {
	return l.tokens <= p.budget.MaxTokens && (!p.mediaBinding || l.media <= p.budget.MaxMediaBytes)
}

// levels is the cut a trace makes so far, a level per leaf.
func (p *problem) levels(tr *trace) []int {
	out := make([]int, len(p.leaves))
	visit(tr, func(it item) {
		if !it.isRun() {
			nd := &p.nodes[it.sum]
			for i := nd.a; i <= nd.b; i++ {
				out[i] = nd.s.Level
			}
		}
	})
	return out
}

// span is a run of leaves a..b a cut folds at level.
type span struct{ a, b, level int }

// folds is the cut a trace makes as its folded spans in leaf order; every
// other leaf is raw.
func (p *problem) folds(tr *trace) []span {
	var out []span
	visit(tr, func(it item) {
		if !it.isRun() {
			nd := &p.nodes[it.sum]
			out = append(out, span{nd.a, nd.b, nd.s.Level})
		}
	})
	return out
}

// compareCuts orders two cuts by their signatures, "id:level" joined by "|"
// in leaf order, compared bytewise.
func (p *problem) compareCuts(x, y []span) int {
	n := len(p.leaves)
	at := func(s []span, k, i int) (level, next int) {
		if k < len(s) && s[k].a <= i {
			return s[k].level, s[k].b + 1
		}
		if k < len(s) {
			return 0, s[k].a
		}
		return 0, n
	}
	for i, kx, ky := 0, 0, 0; i < n; {
		lx, nx := at(x, kx, i)
		ly, ny := at(y, ky, i)
		if lx != ly {
			sx, sy := strconv.Itoa(lx), strconv.Itoa(ly)
			if i < n-1 {
				sx, sy = sx+"|", sy+"|"
			}
			return strings.Compare(sx, sy)
		}
		i = min(nx, ny)
		if kx < len(x) && i > x[kx].b {
			kx++
		}
		if ky < len(y) && i > y[ky].b {
			ky++
		}
	}
	return 0
}

type cellKey struct {
	intact      bool
	matched     int
	cachedUnits int
	cached      int
	tokens      int64
	cont, fid   int64
}

func bucket(v, size float64) int64 {
	if size > 0 {
		return int64(math.Floor(v / size))
	}
	return 0
}

// key is a label's grid cell. An unbucketed metric does not split cells:
// exact dominance then decides within one.
func (s *searcher) key(l *label) cellKey {
	p := s.p
	t := int64(l.tokens)
	if b := int64(p.search.TokenBucket); b > 0 {
		t = (t + b - 1) / b
	}
	k := cellKey{tokens: t, cont: bucket(l.cont, p.search.ContinuityBucket), fid: bucket(l.fid, p.search.FidelityBucket)}
	if p.cache {
		k.intact, k.cachedUnits, k.cached = l.intact, l.cachedUnits, l.cached
		if l.intact {
			k.matched = l.matched
		}
	}
	return k
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpInt[T int | int64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ref is a label not yet built: the prefix l, composed with a subtree's own
// label d when d is set, and the metrics the pair would have.
type ref struct {
	l, d *label
	m    label
}

func (p *problem) metrics(l, d *label) label {
	if d == nil {
		return *l
	}
	m := *l
	m.tokens += d.tokens
	m.ext += d.ext
	m.media += d.media
	m.cont += d.cont
	m.fid += d.fid
	m.env = l.env.plus(d.env)
	m.mediaCovered = l.mediaCovered || d.mediaCovered
	if l.intact {
		m.intact, m.matched = d.intact, d.matched
		if d.cachedUnits >= 0 {
			m.cached, m.cachedUnits = d.cached, d.cachedUnits
		}
	}
	return m
}

func (r ref) build() *label {
	if r.d == nil {
		return r.l
	}
	return compose(r.l, r.d)
}

type ranker struct {
	p    *problem
	sigs map[[2]*label][]span
}

func (r *ranker) sig(x ref) []span {
	key := [2]*label{x.l, x.d}
	if v, ok := r.sigs[key]; ok {
		return v
	}
	v := r.p.folds(x.l.tr)
	if x.d != nil {
		v = append(slices.Clip(v), r.p.folds(x.d.tr)...)
	}
	r.sigs[key] = v
	return v
}

// order is the representative order: fidelity, continuity, tokens, more
// extension under a cache, less media under a binding media wall, signature.
func (r *ranker) order(x, y ref) int {
	a, b := &x.m, &y.m
	if c := cmpFloat(a.fid, b.fid); c != 0 {
		return c
	}
	if c := cmpFloat(a.cont, b.cont); c != 0 {
		return c
	}
	if c := cmpInt(a.tokens, b.tokens); c != 0 {
		return c
	}
	if r.p.cache {
		if c := cmpInt(b.ext, a.ext); c != 0 {
			return c
		}
	}
	if r.p.mediaBinding {
		if c := cmpInt(a.media, b.media); c != 0 {
			return c
		}
	}
	return r.p.compareCuts(r.sig(x), r.sig(y))
}

const (
	byFidelity = iota
	byContinuity
	byTokens
	byExtension
	byMedia
	roles
)

// better reports whether x precedes y as the cell's representative in role.
func (r *ranker) better(role int, x, y ref) bool {
	var c int
	switch role {
	case byContinuity:
		c = cmpFloat(x.m.cont, y.m.cont)
	case byTokens:
		c = cmpInt(x.m.tokens, y.m.tokens)
	case byExtension:
		c = cmpInt(y.m.ext, x.m.ext)
	case byMedia:
		c = cmpInt(x.m.media, y.m.media)
	}
	return c < 0 || c == 0 && r.order(x, y) < 0
}

func (p *problem) dominates(a, b *label) bool {
	if p.cache && a.ext < b.ext || p.mediaBinding && a.media > b.media {
		return false
	}
	return a.tokens <= b.tokens && a.cont <= b.cont && a.fid <= b.fid &&
		(a.tokens < b.tokens || a.cont < b.cont || a.fid < b.fid ||
			p.cache && a.ext > b.ext || p.mediaBinding && a.media < b.media)
}

// cell is one grid cell of a prune: its representatives and, over every
// path streamed into it, the bounds the representatives' envelopes take.
// Without a grid it keeps every member for exact dominance.
type cell struct {
	n       int
	best    [roles]ref
	members []ref
	// The largest envelope, and the extremes of each metric, of the paths.
	env         envelope
	tokens, ext int
	cont, fid   float64
	media       int64
	covered     bool
}

// pruner keeps, per grid cell, the representatives of the labels streamed
// through it, so a product of labels and subtree sets is never built.
type pruner struct {
	s     *searcher
	r     *ranker
	grid  bool
	cells map[cellKey]*cell
	order []cellKey
}

func (s *searcher) pruner() *pruner {
	p := s.p
	return &pruner{s: s, r: &ranker{p: p, sigs: map[[2]*label][]span{}},
		grid: p.search.ContinuityBucket > 0 && p.search.FidelityBucket > 0, cells: map[cellKey]*cell{}}
}

// each streams the pairs of a batch: every label alone, or composed with
// each label of its own set.
type batch func(yield func(l, d *label))

func (pr *pruner) add(each batch) {
	p := pr.s.p
	each(func(l, d *label) {
		if d != nil && (l.tokens+d.tokens > p.budget.MaxTokens || p.mediaBinding && l.media+d.media > p.budget.MaxMediaBytes) {
			return
		}
		x := ref{l: l, d: d, m: p.metrics(l, d)}
		if !p.fits(&x.m) {
			return
		}
		m := &x.m
		k := pr.s.key(m)
		c := pr.cells[k]
		if c == nil {
			c = &cell{env: m.env, tokens: m.tokens, ext: m.ext, cont: m.cont, fid: m.fid, media: m.media, covered: m.mediaCovered}
			pr.cells[k] = c
			pr.order = append(pr.order, k)
		}
		c.n++
		c.env = envelope{math.Max(c.env.token, m.env.token), math.Max(c.env.cont, m.env.cont),
			math.Max(c.env.fid, m.env.fid), math.Max(c.env.cache, m.env.cache)}
		c.tokens, c.ext, c.media = max(c.tokens, m.tokens), max(c.ext, m.ext), min(c.media, m.media)
		c.cont, c.fid = math.Min(c.cont, m.cont), math.Min(c.fid, m.fid)
		c.covered = c.covered || m.mediaCovered
		if !pr.grid {
			c.members = append(c.members, x)
			return
		}
		if c.n == 1 {
			for role := range c.best {
				c.best[role] = x
			}
			return
		}
		for role := range c.best {
			if (role != byExtension || p.cache) && (role != byMedia || p.mediaBinding) && pr.r.better(role, x, c.best[role]) {
				c.best[role] = x
			}
		}
	})
}

func same(x, y ref) bool { return x.l == y.l && x.d == y.d }

func (pr *pruner) representatives(c *cell) []ref {
	p := pr.s.p
	var reps []ref
	if !pr.grid {
		for _, x := range c.members {
			if !slices.ContainsFunc(c.members, func(o ref) bool { return !same(o, x) && p.dominates(&o.m, &x.m) }) {
				reps = append(reps, x)
			}
		}
		return reps
	}
	for role, x := range c.best {
		if (role != byExtension || p.cache) && (role != byMedia || p.mediaBinding) &&
			!slices.ContainsFunc(reps, func(y ref) bool { return same(x, y) }) {
			reps = append(reps, x)
		}
	}
	return reps
}

// labels builds the representatives, cell by cell in first-seen order. A
// representative stands in for every path of its cell: its envelope grows
// by how much worse than the cell's best value of each metric it is (a path
// is only ever covered by one with no more tokens), and it is marked
// covered when the media wall binds and another path had less media.
func (pr *pruner) labels() ([]*label, error) {
	p := pr.s.p
	var out []*label
	for _, k := range pr.order {
		c := pr.cells[k]
		if c.n == 1 {
			x := c.best[0]
			if !pr.grid {
				x = c.members[0]
			}
			out = append(out, x.build())
			continue
		}
		for _, x := range pr.representatives(c) {
			b := *x.build()
			b.env = envelope{
				token: math.Max(b.env.token, c.env.token+float64(c.tokens-b.tokens)),
				cont:  math.Max(b.env.cont, c.env.cont+math.Max(0, b.cont-c.cont)),
				fid:   math.Max(b.env.fid, c.env.fid+math.Max(0, b.fid-c.fid)),
			}
			if p.cache {
				b.env.cache = math.Max(x.m.env.cache, c.env.cache+math.Max(0, float64(c.ext-b.ext)))
			}
			b.mediaCovered = c.covered || p.mediaBinding && b.media > c.media
			out = append(out, &b)
		}
	}
	s := pr.s
	s.stats.labels += len(out)
	s.stats.maxAtState = max(s.stats.maxAtState, len(out))
	if len(out) > s.p.search.LabelCeiling {
		return nil, errCeiling
	}
	return out, nil
}

func (s *searcher) prune(labels []*label) ([]*label, error) {
	each := func(yield func(l, d *label)) {
		for _, l := range labels {
			yield(l, nil)
		}
	}
	pr := s.pruner()
	pr.add(each)
	return pr.labels()
}

// own is the set of ways through summary k for a label entering it, as
// labels of its own: for a label whose cache prefix has broken, one set per
// summary; for the label still following the cached request, one per entry
// unit. Composing them onto the entering labels, pruned on the same grid,
// takes the place of walking every label through the subtree.
func (s *searcher) own(k int, entry *label) ([]*label, error) {
	if !entry.intact {
		if set, ok := s.broken[k]; ok {
			return set, nil
		}
	} else if set, ok := s.intact[[2]int{k, entry.matched}]; ok {
		return set, nil
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	zero := &label{intact: entry.intact, matched: entry.matched, cachedUnits: -1}
	nd := &s.p.nodes[k]
	var selected []*label
	if nd.selectable {
		selected = append(selected, s.p.applySummary(zero, k))
	}
	expanded, err := s.items(nd.items, []*label{zero})
	if err != nil {
		return nil, err
	}
	set, err := s.prune(append(selected, expanded...))
	if err != nil {
		return nil, err
	}
	if entry.intact {
		s.intact[[2]int{k, entry.matched}] = set
	} else {
		s.broken[k] = set
	}
	return set, nil
}

// through takes every label through summary k. Once the pairs streamed
// exceed the label ceiling, the representatives so far are built and stream
// on with the rest, which keeps the same representatives.
func (s *searcher) through(k int, in []*label) ([]*label, error) {
	sets := make([][]*label, len(in))
	for i, l := range in {
		set, err := s.own(k, l)
		if err != nil {
			return nil, err
		}
		sets[i] = set
	}
	var kept []*label
	for from := 0; from < len(in); {
		to, pairs := from, len(kept)
		for to < len(in) && pairs <= s.p.search.LabelCeiling {
			pairs += len(sets[to])
			to++
		}
		each := func(yield func(l, d *label)) {
			for _, l := range kept {
				yield(l, nil)
			}
			for i := from; i < to; i++ {
				for _, d := range sets[i] {
					yield(in[i], d)
				}
			}
		}
		pr := s.pruner()
		pr.add(each)
		var err error
		if kept, err = pr.labels(); err != nil {
			return nil, err
		}
		from = to
	}
	return kept, nil
}

// items walks a node's children; a run of leaves is one step.
func (s *searcher) items(items []item, labels []*label) ([]*label, error) {
	var err error
	for _, it := range items {
		if !it.isRun() {
			if labels, err = s.through(it.sum, labels); err != nil {
				return nil, err
			}
			continue
		}
		next := make([]*label, 0, len(labels))
		for _, l := range labels {
			next = append(next, s.p.applyRun(l, it.a, it.b))
		}
		if labels, err = s.prune(next); err != nil {
			return nil, err
		}
	}
	return labels, nil
}

// run walks the forest. The trailing protected leaves are the same for every
// cut, so they are added after the walk, unpruned: the grid places a label
// by the tokens of the leaves that can still change.
func (s *searcher) run() ([]*label, error) {
	s.broken, s.intact = map[int][]*label{}, map[[2]int][]*label{}
	roots, tail := s.p.splitTail()
	labels, err := s.items(roots, []*label{s.p.start()})
	if err != nil || tail.a > tail.b {
		return labels, err
	}
	out := labels[:0]
	for _, l := range labels {
		if l = s.p.applyRun(l, tail.a, tail.b); s.p.fits(l) {
			out = append(out, l)
		}
	}
	return out, nil
}

// splitTail separates the protected leaves after the last summary.
func (p *problem) splitTail() ([]item, item) {
	roots := p.roots
	if len(roots) == 0 || !roots[len(roots)-1].isRun() {
		return roots, item{-1, 0, -1}
	}
	last := roots[len(roots)-1]
	a := last.b + 1
	for a > last.a && p.leaves[a-1].Protected {
		a--
	}
	tail := item{-1, a, last.b}
	if a == last.a {
		return roots[:len(roots)-1], tail
	}
	head := slices.Clone(roots)
	head[len(head)-1].b = a - 1
	return head, tail
}
