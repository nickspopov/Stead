package resolution

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

// item is one child of a node, in order: a summary node, or the raw leaves
// a..b between summaries.
type item struct{ sum, a, b int }

func (it item) isRun() bool { return it.sum < 0 }

type node struct {
	s          Summary
	a, b       int
	selectable bool
	items      []item
	fid, cont  float64
	ext        int
	keeps      bool // selecting it keeps every prior leaf under it as presented
}

type problem struct {
	leaves []Leaf
	nodes  []node // parents before children
	roots  []item
	budget Budget
	pol    Policy
	search Search
	prior  *Presentation

	prevLevel []int // -1 for a leaf new since the prior presentation
	prevSum   []int64
	fidBase   []float64
	contBase  []float64

	// Prefix sums over leaves rendered raw.
	pTok   []int
	pMedia []int64
	pCont  []float64
	pExt   []int
	pMoved []int // leaves presented above raw

	mediaBinding bool
	cache        bool
	cacheUnits   []Unit
	marker       []bool // by cached unit count
	markerOffset []int  // message tokens of the first k cached units
	price        float64
}

func newProblem(in Input) (*problem, error) {
	if err := validate(in.Policy, in.Search); err != nil {
		return nil, err
	}
	if in.Budget.MaxTokens <= 0 || in.Budget.FixedTokens < 0 || in.Budget.MaxMediaBytes < 0 {
		return nil, errors.New("resolution: budget needs a positive token wall and non-negative fixed tokens and media wall")
	}
	n := len(in.Leaves)
	p := &problem{leaves: in.Leaves, budget: in.Budget, pol: in.Policy, search: in.Search, prior: in.Prior,
		prevLevel: make([]int, n), prevSum: make([]int64, n), fidBase: make([]float64, n), contBase: make([]float64, n),
		pTok: make([]int, n+1), pMedia: make([]int64, n+1), pCont: make([]float64, n+1), pExt: make([]int, n+1), pMoved: make([]int, n+1)}
	protected := make([]int, n+1)
	inPrior := make([]int, n+1)
	var media int64
	midpoint := make([]float64, n)
	distance := 0.0
	for i := n - 1; i >= 0; i-- {
		midpoint[i] = distance + float64(in.Leaves[i].Tokens)/2
		distance += float64(in.Leaves[i].Tokens)
	}
	for i, l := range in.Leaves {
		if l.Tokens < 0 || l.MediaBytes < 0 {
			return nil, fmt.Errorf("resolution: leaf %d has negative size", l.ID)
		}
		if i > 0 && l.ID <= in.Leaves[i-1].ID {
			return nil, fmt.Errorf("resolution: leaf %d is out of order", l.ID)
		}
		media += l.MediaBytes
		p.prevLevel[i] = -1
		if !l.Protected {
			p.fidBase[i] = fidelityBase(l, float64(n-i), in.Policy)
		}
		cont, ext := 0.0, 0
		if in.Prior != nil {
			if prev, ok := in.Prior.Leaves[l.ID]; ok {
				p.prevLevel[i], p.prevSum[i] = prev.Level, prev.Summary
				p.contBase[i] = continuityBase(l, prev, in.Prior.CurrentSeq, midpoint[i], in.Policy)
				if prev.Level != 0 {
					cont = p.contBase[i] * float64(prev.Level)
				}
				inPrior[i+1] = 1
			} else {
				ext = l.Tokens
			}
		}
		p.pTok[i+1] = p.pTok[i] + l.Tokens
		p.pMedia[i+1] = p.pMedia[i] + l.MediaBytes
		p.pCont[i+1] = p.pCont[i] + cont
		p.pExt[i+1] = p.pExt[i] + ext
		moved := 0
		if p.prevLevel[i] > 0 {
			moved = 1
		}
		p.pMoved[i+1] = p.pMoved[i] + moved
		inPrior[i+1] += inPrior[i]
		protected[i+1] = protected[i]
		if l.Protected {
			protected[i+1]++
		}
	}
	p.mediaBinding = in.Budget.MaxMediaBytes > 0 && media > in.Budget.MaxMediaBytes
	if err := p.buildForest(in.Summaries, protected, inPrior); err != nil {
		return nil, err
	}
	if in.Cache != nil {
		p.cache = true
		p.cacheUnits = in.Cache.Units
		p.marker = make([]bool, len(in.Cache.Units)+1)
		for _, m := range in.Cache.Markers {
			if m > 0 && m <= len(in.Cache.Units) {
				p.marker[m] = true
			}
		}
		// A unit gone from this solve never matches, so the offsets past
		// it are never read.
		leafAt := make(map[int64]int, n)
		for _, l := range in.Leaves {
			leafAt[l.ID] = l.Tokens
		}
		recall := make(map[int64]int, len(p.nodes))
		for _, nd := range p.nodes {
			recall[nd.s.ID] = nd.s.RecallTokens
		}
		p.markerOffset = make([]int, len(in.Cache.Units)+1)
		for k, u := range in.Cache.Units {
			tokens := leafAt[u.ID]
			if u.Summary {
				tokens = recall[u.ID]
			}
			p.markerOffset[k+1] = p.markerOffset[k] + tokens
		}
		p.price = math.Max(0, in.Policy.CacheWritePrice-in.Policy.CacheReadPrice)
	}
	return p, nil
}

func (p *problem) buildForest(summaries []Summary, protected, inPrior []int) error {
	n := len(p.leaves)
	nodes := make([]node, 0, len(summaries))
	for _, s := range summaries {
		if s.Level < 1 || s.RecallTokens < 0 {
			return fmt.Errorf("resolution: summary %d needs a level of at least 1 and non-negative tokens", s.ID)
		}
		a := sort.Search(n, func(i int) bool { return p.leaves[i].ID >= s.First })
		b := sort.Search(n, func(i int) bool { return p.leaves[i].ID > s.Last }) - 1
		if a > b {
			return fmt.Errorf("resolution: summary %d covers no leaf", s.ID)
		}
		nodes = append(nodes, node{s: s, a: a, b: b})
	}
	sort.Slice(nodes, func(i, j int) bool {
		x, y := nodes[i], nodes[j]
		if x.a != y.a {
			return x.a < y.a
		}
		if x.b != y.b {
			return x.b > y.b
		}
		if x.s.Level != y.s.Level {
			return x.s.Level > y.s.Level
		}
		return x.s.ID < y.s.ID
	})
	children := make([][]int, len(nodes))
	var roots []int
	var stack []int
	for i := range nodes {
		s := &nodes[i]
		for len(stack) > 0 && nodes[stack[len(stack)-1]].b < s.a {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			roots = append(roots, i)
		} else {
			top := nodes[stack[len(stack)-1]]
			if s.b > top.b || top.s.Level <= s.s.Level {
				return fmt.Errorf("resolution: summaries %d and %d do not nest", top.s.ID, s.s.ID)
			}
			children[stack[len(stack)-1]] = append(children[stack[len(stack)-1]], i)
		}
		stack = append(stack, i)
		s.selectable = protected[s.b+1] == protected[s.a]
		if !s.selectable {
			continue
		}
		level := float64(s.s.Level)
		for k := s.a; k <= s.b; k++ {
			s.fid += p.fidBase[k] * level
			if pl := p.prevLevel[k]; pl >= 0 && (pl != s.s.Level || p.prevSum[k] != s.s.ID) {
				s.cont += p.contBase[k] * math.Max(1, math.Abs(level-float64(pl)))
			}
		}
		if p.prior != nil && inPrior[s.b+1] == inPrior[s.a] {
			s.ext = s.s.RecallTokens
		}
	}
	byID := make(map[int64]int, len(nodes))
	for i := range nodes {
		byID[nodes[i].s.ID] = i
	}
	presented := make([]int, len(nodes))
	for i, pl := range p.prevLevel {
		if k, ok := byID[p.prevSum[i]]; ok && pl > 0 && pl == nodes[k].s.Level && nodes[k].a <= i && i <= nodes[k].b {
			presented[k]++
		}
	}
	for i := range nodes {
		nd := &nodes[i]
		nd.items = itemsOver(nodes, children[i], nd.a, nd.b)
		nd.keeps = nd.selectable && presented[i] == inPrior[nd.b+1]-inPrior[nd.a]
	}
	p.nodes = nodes
	p.roots = itemsOver(nodes, roots, 0, n-1)
	return nil
}

func itemsOver(nodes []node, kids []int, a, b int) []item {
	var items []item
	at := a
	for _, k := range kids {
		if nodes[k].a > at {
			items = append(items, item{-1, at, nodes[k].a - 1})
		}
		items = append(items, item{sum: k})
		at = nodes[k].b + 1
	}
	if at <= b {
		items = append(items, item{-1, at, b})
	}
	return items
}
