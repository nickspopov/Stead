package resolution

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"
)

type fixture struct {
	in    Input
	cutAt func(k int) bool
}

// randomInput builds a small laminar forest: L1 over runs of 2-4 leaves,
// L2 over pairs of neighbouring L1s, L3 over pairs of L2s.
func randomInput(r *rand.Rand, n int) Input {
	in := Input{Policy: DefaultPolicy(), Search: DefaultSearch()}
	total := 0
	for i := 0; i < n; i++ {
		l := Leaf{ID: int64(10 + 3*i), Tokens: 100 + r.Intn(5000), Salience: 0.1 + r.Float64(), Protected: r.Intn(12) == 0}
		if r.Intn(6) == 0 {
			l.MediaBytes = int64(1000 + r.Intn(9000))
		}
		total += l.Tokens
		in.Leaves = append(in.Leaves, l)
	}
	id := int64(1)
	var level []Summary
	for a := 0; a < n; {
		b := min(n-1, a+1+r.Intn(3))
		if r.Intn(10) < 7 {
			level = append(level, Summary{ID: id, Level: 1, First: in.Leaves[a].ID, Last: in.Leaves[b].ID, RecallTokens: 50 + r.Intn(400)})
			id++
		}
		a = b + 1
	}
	in.Summaries = append(in.Summaries, level...)
	for lv := 2; lv <= 3 && len(level) > 1; lv++ {
		var next []Summary
		for i := 0; i+1 < len(level); i += 2 {
			if r.Intn(10) < 6 {
				next = append(next, Summary{ID: id, Level: lv, First: level[i].First, Last: level[i+1].Last, RecallTokens: 50 + r.Intn(300)})
				id++
			}
		}
		in.Summaries = append(in.Summaries, next...)
		level = next
	}
	in.Budget = Budget{MaxTokens: total*(40+r.Intn(70))/100 + 1, FixedTokens: r.Intn(2000)}
	return in
}

// withPrior adds a presentation and cache reference from a random cut over
// all but the last few leaves.
func withPrior(t *testing.T, r *rand.Rand, in Input) Input {
	p, err := newProblem(in)
	if err != nil {
		t.Fatal(err)
	}
	sel := map[int]bool{}
	for k := range p.nodes {
		sel[k] = r.Intn(2) == 0
	}
	l := p.walk(func(k int) bool { return sel[k] && p.nodes[k].selectable })
	res := p.result(&candidate{l: l}, &candidate{l: l}, nil, PathSearch, Diagnostics{})
	newLeaves := r.Intn(3)
	prior := &Presentation{CurrentSeq: int64(20 + r.Intn(40)), Leaves: map[int64]Presented{}}
	levelOf := map[int64]int64{}
	visit(l.tr, func(it item) {
		if !it.isRun() {
			nd := p.nodes[it.sum]
			for i := nd.a; i <= nd.b; i++ {
				levelOf[p.leaves[i].ID] = nd.s.ID
			}
		}
	})
	for i, leaf := range in.Leaves[:len(in.Leaves)-newLeaves] {
		prior.Leaves[leaf.ID] = Presented{Level: res.Levels[i], Summary: levelOf[leaf.ID], LastChanged: int64(r.Intn(int(prior.CurrentSeq)))}
	}
	in.Prior = prior
	if r.Intn(2) == 0 {
		units := res.Units[:len(res.Units)-min(len(res.Units), newLeaves)]
		in.Cache = &CacheRef{Units: units, Markers: []int{len(units), len(units) / 2}}
	}
	return in
}

// bruteForce scores every cut that fits the walls.
func bruteForce(p *problem) []*candidate {
	var ofItems func(items []item) [][]int
	ofItems = func(items []item) [][]int {
		combos := [][]int{{}}
		for _, it := range items {
			if it.isRun() {
				continue
			}
			var opts [][]int
			if p.nodes[it.sum].selectable {
				opts = append(opts, []int{it.sum})
			}
			opts = append(opts, ofItems(p.nodes[it.sum].items)...)
			var next [][]int
			for _, c := range combos {
				for _, o := range opts {
					next = append(next, append(slices.Clone(c), o...))
				}
			}
			combos = next
		}
		return combos
	}
	var pool []*label
	for _, cut := range ofItems(p.roots) {
		set := map[int]bool{}
		for _, k := range cut {
			set[k] = true
		}
		if l := p.walk(func(k int) bool { return set[k] }); p.fits(l) {
			pool = append(pool, l)
		}
	}
	if len(pool) == 0 {
		return nil
	}
	return p.score(pool)
}

func bruteSelect(p *problem, all []*candidate) *candidate {
	if p.prior != nil && p.search.AdoptEpsilon > 0 {
		for _, c := range all {
			if c.carried {
				if c.sc.Total <= all[0].sc.Total+p.search.AdoptEpsilon {
					return c
				}
				break
			}
		}
	}
	return all[0]
}

func find(p *problem, all []*candidate, levels []int) *candidate {
	for _, c := range all {
		if slices.Equal(p.levels(c.l.tr), levels) {
			return c
		}
	}
	return nil
}

func TestBandedAge(t *testing.T) {
	for _, tc := range []struct {
		age   float64
		steps int
		want  float64
	}{
		{0.5, 4, 0.5}, {7, 0, 7}, {1, 4, 1}, {3, 4, 2 * math.Pow(2, 0.5)}, {4, 4, 4}, {5, 1, 4}, {1000, 4, 512 * math.Pow(2, 0.75)},
	} {
		if got := bandedAge(tc.age, tc.steps); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("bandedAge(%v, %d) = %v, want %v", tc.age, tc.steps, got, tc.want)
		}
	}
}

func TestBudgetPenaltyBand(t *testing.T) {
	p := DefaultPolicy()
	if got := budgetPenalty(700, 1000, p); got != 0 {
		t.Fatalf("inside the band: %v", got)
	}
	if got := budgetPenalty(1000, 1000, p); math.Abs(got-4000) > 1e-9 {
		t.Fatalf("at the wall: %v", got)
	}
	if got := budgetPenalty(0, 1000, p); math.Abs(got-1000) > 1e-9 {
		t.Fatalf("empty: %v", got)
	}
}

// With an exact grid the search agrees with exhaustive scoring, hysteresis
// included.
func TestExactSearchMatchesBruteForce(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for trial := 0; trial < 300; trial++ {
		in := randomInput(r, 6+r.Intn(12))
		if trial%2 == 1 {
			in = withPrior(t, r, in)
		}
		if trial%3 == 0 {
			in.Budget.MaxMediaBytes = int64(5000 + r.Intn(20000))
		}
		in.Search = Search{LabelCeiling: 1 << 20, AdoptEpsilon: []float64{0, 50, 3000}[trial%3]}
		p, err := newProblem(in)
		if err != nil {
			t.Fatal(err)
		}
		all := bruteForce(p)
		res, err := Solve(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		if all == nil {
			if !res.Exhausted {
				t.Fatalf("trial %d: no cut fits but not exhausted", trial)
			}
			continue
		}
		want := bruteSelect(p, all)
		if wl := p.levels(want.l.tr); !slices.Equal(res.Levels, wl) || math.Abs(res.Diagnostics.Selected.Total-want.sc.Total) > 1e-6 {
			t.Fatalf("trial %d: selected %v (%v), want %v (%v)", trial, res.Levels, res.Diagnostics.Selected.Total, wl, want.sc.Total)
		}
	}
}

// On the standard grid the selection's true score stays within the reported
// bound of the exhaustive optimum, and the certificate never keeps a layout
// the search would not.
func TestGridSearchWithinBound(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	certified := 0
	for trial := 0; trial < 300; trial++ {
		in := withPrior(t, r, randomInput(r, 6+r.Intn(12)))
		p, _ := newProblem(in)
		all := bruteForce(p)
		res, err := Solve(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		if all == nil {
			continue
		}
		got := find(p, all, res.Levels)
		if got == nil {
			t.Fatalf("trial %d: selected cut %v does not fit", trial, res.Levels)
		}
		if gap := got.sc.Total - all[0].sc.Total; gap > res.Diagnostics.ApproximationBound+1e-6 {
			t.Fatalf("trial %d: gap %v exceeds bound %v", trial, gap, res.Diagnostics.ApproximationBound)
		}
		if res.Diagnostics.Path == PathCertificate {
			certified++
			if !got.carried {
				t.Fatalf("trial %d: certificate kept a cut that moves the prior", trial)
			}
			if want := bruteSelect(p, all); !want.carried {
				t.Fatalf("trial %d: certificate kept the prior, exhaustive hysteresis would move", trial)
			}
		}
	}
	if certified == 0 {
		t.Fatal("no trial was certified")
	}
}

func chain(n, tokens int) Input {
	in := Input{Policy: DefaultPolicy(), Search: DefaultSearch()}
	for i := 0; i < n; i++ {
		in.Leaves = append(in.Leaves, Leaf{ID: int64(i + 1), Tokens: tokens, Salience: 1})
	}
	return in
}

func allRaw(in Input, seq int64) *Presentation {
	pr := &Presentation{CurrentSeq: seq, Leaves: map[int64]Presented{}}
	for _, l := range in.Leaves {
		pr.Leaves[l.ID] = Presented{}
	}
	return pr
}

func TestHysteresisKeepsRawWithinEpsilon(t *testing.T) {
	in := chain(10, 1000)
	in.Summaries = []Summary{{ID: 1, Level: 1, First: 1, Last: 4, RecallTokens: 100}}
	in.Budget.MaxTokens = 10_500 // all raw sits above the band
	in.Prior = allRaw(in, 40)
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Diagnostics.Path != PathCertificate || slices.Max(res.Levels) != 0 {
		t.Fatalf("want the raw layout certified, got %s %v", res.Diagnostics.Path, res.Levels)
	}
	in.Search.Certificate = false
	res, _ = Solve(context.Background(), in)
	if res.Diagnostics.Path != PathCarried || slices.Max(res.Levels) != 0 {
		t.Fatalf("want the raw layout carried, got %s %v", res.Diagnostics.Path, res.Levels)
	}
	in.Search.AdoptEpsilon = 1
	res, _ = Solve(context.Background(), in)
	if res.Diagnostics.Path != PathSearch || res.Levels[0] != 1 {
		t.Fatalf("want the fold adopted, got %s %v", res.Diagnostics.Path, res.Levels)
	}
	if want := []Unit{{Summary: true, ID: 1}, {ID: 5}}; !slices.Equal(res.Units[:2], want) {
		t.Fatalf("units %v", res.Units)
	}
}

func TestExhaustedReturnsMinimumCut(t *testing.T) {
	in := chain(6, 1000)
	in.Summaries = []Summary{{ID: 1, Level: 1, First: 1, Last: 3, RecallTokens: 100}, {ID: 2, Level: 1, First: 4, Last: 6, RecallTokens: 100}}
	in.Budget.MaxTokens = 150
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Exhausted || res.Diagnostics.MinTokens != 200 || !slices.Equal(res.Levels, []int{1, 1, 1, 1, 1, 1}) {
		t.Fatalf("got %+v", res)
	}
}

func TestMediaWallForcesFold(t *testing.T) {
	in := chain(6, 1000)
	in.Leaves[1].MediaBytes = 5_000_000
	in.Summaries = []Summary{{ID: 1, Level: 1, First: 1, Last: 3, RecallTokens: 300}}
	in.Budget = Budget{MaxTokens: 100_000, MaxMediaBytes: 4_000_000}
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Exhausted || res.Levels[1] != 1 || res.Diagnostics.Selected.MediaBytes != 0 {
		t.Fatalf("got %v %+v", res.Levels, res.Diagnostics.Selected)
	}
	in.Budget.MaxMediaBytes = 0
	res, _ = Solve(context.Background(), in)
	if res.Levels[1] != 0 {
		t.Fatalf("without a wall the media leaf should stay raw: %v", res.Levels)
	}
}

func TestProtectedSummaryNeverSelected(t *testing.T) {
	in := chain(8, 5000)
	in.Leaves[2].Protected = true
	in.Summaries = []Summary{
		{ID: 1, Level: 1, First: 1, Last: 2, RecallTokens: 10},
		{ID: 2, Level: 2, First: 1, Last: 4, RecallTokens: 10},
		{ID: 3, Level: 1, First: 5, Last: 8, RecallTokens: 10},
	}
	in.Budget.MaxTokens = 16_000
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Levels, []int{1, 1, 0, 0, 1, 1, 1, 1}) {
		t.Fatalf("levels %v", res.Levels)
	}
}

func TestCacheChurnPricesEarlyChange(t *testing.T) {
	in := chain(8, 1000)
	in.Summaries = []Summary{{ID: 1, Level: 1, First: 1, Last: 2, RecallTokens: 100}, {ID: 2, Level: 1, First: 7, Last: 8, RecallTokens: 100}}
	in.Budget.MaxTokens = 100_000
	in.Prior = allRaw(in, 10)
	units := make([]Unit, 8)
	for i := range units {
		units[i] = Unit{ID: int64(i + 1)}
	}
	in.Cache = &CacheRef{Units: units, Markers: []int{8}}
	p, err := newProblem(in)
	if err != nil {
		t.Fatal(err)
	}
	early := p.walk(func(k int) bool { return p.nodes[k].s.ID == 1 })
	late := p.walk(func(k int) bool { return p.nodes[k].s.ID == 2 })
	if got := p.churn(p.walk(func(int) bool { return false })); got != 0 {
		t.Fatalf("carried churn %v", got)
	}
	if e, l := p.churn(early), p.churn(late); e != 6100*1.9 || l != 6100*1.9 {
		// One marker at the end: any change loses the whole prefix.
		t.Fatalf("churn early %v late %v", e, l)
	}
	in.Cache.Markers = []int{6, 8}
	p, _ = newProblem(in)
	early = p.walk(func(k int) bool { return p.nodes[k].s.ID == 1 })
	late = p.walk(func(k int) bool { return p.nodes[k].s.ID == 2 })
	if e, l := p.churn(early), p.churn(late); e <= l || l != 100*1.9 {
		t.Fatalf("churn early %v late %v", e, l)
	}
}

func TestDeterministicAndOrderIndependent(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	in := withPrior(t, r, randomInput(r, 18))
	first, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		shuffled := in
		shuffled.Summaries = slices.Clone(in.Summaries)
		r.Shuffle(len(shuffled.Summaries), func(a, b int) {
			shuffled.Summaries[a], shuffled.Summaries[b] = shuffled.Summaries[b], shuffled.Summaries[a]
		})
		again, err := Solve(context.Background(), shuffled)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(first.Levels, again.Levels) || !slices.Equal(first.Units, again.Units) || first.Diagnostics.Selected != again.Diagnostics.Selected {
			t.Fatal("selection depends on input order")
		}
	}
}

func TestLabelCeilingTakesMinimumCut(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	in := randomInput(r, 18)
	in.Search = Search{LabelCeiling: 1}
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Diagnostics.Path != PathCeiling || res.Diagnostics.Selected.Tokens != res.Diagnostics.MinTokens {
		t.Fatalf("got %s %+v", res.Diagnostics.Path, res.Diagnostics.Selected)
	}
}

// Past the label ceiling neither independent minimum may be returned unless
// it fits both walls.
func TestCeilingWitnessFitsBothWalls(t *testing.T) {
	in := Input{Policy: DefaultPolicy(), Search: Search{TokenBucket: 1, LabelCeiling: 1},
		Leaves:    []Leaf{{ID: 1, Tokens: 1, MediaBytes: 1, Salience: 1}, {ID: 2, Tokens: 1, MediaBytes: 1, Salience: 1}},
		Summaries: []Summary{{ID: 1, Level: 1, First: 1, Last: 1, RecallTokens: 4}, {ID: 2, Level: 1, First: 2, Last: 2, RecallTokens: 4}},
		Budget:    Budget{MaxTokens: 5, MaxMediaBytes: 1}}
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	d := res.Diagnostics
	if !res.Exhausted || d.Path != PathExhausted || d.Bounded {
		t.Fatalf("got %s exhausted=%v bounded=%v tokens=%d media=%d", d.Path, res.Exhausted, d.Bounded, d.Selected.Tokens, d.Selected.MediaBytes)
	}
	in.Budget.MaxMediaBytes = 2
	res, _ = Solve(context.Background(), in)
	if d := res.Diagnostics; res.Exhausted || d.Path != PathCeiling || d.Selected.Tokens > 5 || d.Selected.MediaBytes > 2 {
		t.Fatalf("got %s tokens=%d media=%d", d.Path, d.Selected.Tokens, d.Selected.MediaBytes)
	}
}

func TestInvalidInput(t *testing.T) {
	in := chain(6, 100)
	in.Budget.MaxTokens = 1000
	in.Summaries = []Summary{{ID: 1, Level: 1, First: 1, Last: 3}, {ID: 2, Level: 2, First: 2, Last: 5}}
	if _, err := Solve(context.Background(), in); err == nil {
		t.Fatal("crossing ranges accepted")
	}
	in.Summaries = []Summary{{ID: 1, Level: 2, First: 1, Last: 3}, {ID: 2, Level: 2, First: 2, Last: 3}}
	if _, err := Solve(context.Background(), in); err == nil {
		t.Fatal("non-increasing levels accepted")
	}
	in.Summaries = nil
	in.Policy = Policy{}
	if _, err := Solve(context.Background(), in); err == nil {
		t.Fatal("zero policy accepted")
	}
}

func TestCancellation(t *testing.T) {
	in := scaleInput(2000)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Solve(ctx, in); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	p, err := newProblem(in)
	if err != nil {
		t.Fatal(err)
	}
	s := &searcher{p: p, ctx: ctx}
	if _, err := s.run(); !errors.Is(err, context.Canceled) {
		t.Fatalf("search got %v", err)
	}
}

// scaleInput is a long conversation: L1 over 12 messages, L2 over 6 L1s, L3
// over 4 L2s, the newest 400 messages unfolded and protected.
func scaleInput(n int) Input {
	in := chain(n, 0)
	total := 0
	for i := range in.Leaves {
		in.Leaves[i].Tokens = 50 + (i*7919)%900
		in.Leaves[i].Salience = 0.3 + float64(i%7)/10
		in.Leaves[i].Protected = i >= n-400
		total += in.Leaves[i].Tokens
	}
	id := int64(1)
	folded := n - 400
	for _, g := range []struct{ level, size, recall int }{{1, 12, 600}, {2, 72, 900}, {3, 288, 1200}} {
		for a := 0; a+g.size <= folded; a += g.size {
			in.Summaries = append(in.Summaries, Summary{ID: id, Level: g.level, First: int64(a + 1), Last: int64(a + g.size), RecallTokens: g.recall})
			id++
		}
	}
	in.Budget.MaxTokens = total * 8 / 10
	return in
}

func TestScale(t *testing.T) {
	n := 20_000
	if testing.Short() {
		n = 4000
	}
	in := scaleInput(n)
	start := time.Now()
	res, err := Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Since(start)
	if res.Exhausted || res.Diagnostics.Selected.Tokens > in.Budget.MaxTokens || res.Diagnostics.Path != PathSearch {
		t.Fatalf("first solve: %+v", res.Diagnostics)
	}
	// The next compile carries that layout and appends 20 messages.
	prior := &Presentation{CurrentSeq: 1, Leaves: map[int64]Presented{}}
	ids := map[int64]int64{}
	for _, u := range res.Units {
		if u.Summary {
			for _, s := range in.Summaries {
				if s.ID == u.ID {
					for m := s.First; m <= s.Last; m++ {
						ids[m] = s.ID
					}
				}
			}
		}
	}
	for i, l := range in.Leaves {
		prior.Leaves[l.ID] = Presented{Level: res.Levels[i], Summary: ids[l.ID]}
	}
	next := in
	next.Leaves = slices.Clone(in.Leaves)
	for i := 0; i < 20; i++ {
		next.Leaves = append(next.Leaves, Leaf{ID: int64(n + i + 1), Tokens: 300, Salience: 1, Protected: true})
	}
	next.Prior = prior
	next.Cache = &CacheRef{Units: res.Units, Markers: []int{len(res.Units)}}
	start = time.Now()
	again, err := Solve(context.Background(), next)
	if err != nil {
		t.Fatal(err)
	}
	second := time.Since(start)
	if again.Diagnostics.Path != PathCertificate || !slices.Equal(again.Levels[:n], res.Levels) {
		t.Fatalf("second solve: %s", again.Diagnostics.Path)
	}
	// A tighter wall moves the carried layout: a search with the cache relevant.
	next.Budget.MaxTokens = res.Diagnostics.Selected.Tokens * 8 / 10
	start = time.Now()
	moved, err := Solve(context.Background(), next)
	if err != nil {
		t.Fatal(err)
	}
	third := time.Since(start)
	if moved.Exhausted || moved.Diagnostics.Path != PathSearch || moved.Diagnostics.Selected.Tokens > next.Budget.MaxTokens {
		t.Fatalf("third solve: %+v", moved.Diagnostics)
	}
	t.Logf("%d leaves, %d summaries: search %v (%d labels, max %d at a state, %d candidates), certified append %v, cached move %v (%d labels)",
		n, len(in.Summaries), first, res.Diagnostics.Labels, res.Diagnostics.MaxLabelsAtState, res.Diagnostics.Candidates, second,
		third, moved.Diagnostics.Labels)
	if !raceEnabled && (first > 5*time.Second || second > time.Second || third > 5*time.Second) {
		t.Fatalf("too slow: %v, %v, %v", first, second, third)
	}
}
