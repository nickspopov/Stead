// Package resolution chooses, per compile, which stored summaries replace
// which raw messages in a resident context: a deterministic, pure selector
// over an ordered list of leaves and a laminar forest of summaries.
//
// A cut is scored by age-weighted fidelity loss, a quadratic budget band and
// quadratic cache and continuity excess over the candidate pool's floors.
// Hysteresis keeps the carried layout while it scores within an adoption
// epsilon of the best; a budget-tangent lower bound proves that without a
// search when it can, and a bucketed Pareto label search over the forest
// decides otherwise.
package resolution

// Leaf is one message, in chronological order.
type Leaf struct {
	ID         int64
	Tokens     int
	MediaBytes int64
	// Salience weighs the leaf's fidelity and continuity; it is clamped to
	// [0.2, 1], so 1 is neutral and 0 reads as 0.2.
	Salience float64
	// Protected leaves always render raw: head and tail windows, pins.
	// A summary over a protected leaf is never chosen; its children may be.
	Protected bool
}

// Summary covers the leaves whose IDs fall in [First, Last]. Summaries form
// a laminar forest: two ranges are disjoint or nested, and a summary nested
// in another has a lower level. Level is at least 1.
type Summary struct {
	ID           int64
	Level        int
	First, Last  int64
	RecallTokens int
}

// Unit is one rendered block: a raw leaf or a summary's recall.
type Unit struct {
	Summary bool
	ID      int64
}

// Budget bounds the rendered request. Rendered tokens are FixedTokens plus
// the messages' and recalls' tokens; MaxTokens is a hard wall on them and
// the scale of the budget band. MaxMediaBytes, above 0, is a hard wall on
// the media bytes of the leaves rendered raw.
type Budget struct {
	MaxTokens     int
	FixedTokens   int
	MaxMediaBytes int64
}

// Presented is how a leaf rendered in the accepted layout: its level, the
// summary that represented it (0 when raw) and the compile sequence at which
// its representation last changed.
type Presented struct {
	Level       int
	Summary     int64
	LastChanged int64
}

// Presentation is the accepted layout the next compile continues from.
// Leaves absent from it are new since then.
type Presentation struct {
	CurrentSeq int64
	Leaves     map[int64]Presented
}

// CacheRef is the provider cache the accepted request left: its units in
// order and the unit counts its breakpoints cached (a marker of k caches the
// first k units). Pass it only while everything before the first unit is
// unchanged; FixedTokens are taken as part of that stable prefix.
type CacheRef struct {
	Units   []Unit
	Markers []int
}

// Policy is the welfare policy.
type Policy struct {
	Alpha                           float64
	BudgetLowRatio, BudgetHighRatio float64
	BudgetUnderLambda               float64
	BudgetOverLambda                float64
	CacheLambda, CacheScale         float64
	CacheReadPrice, CacheWritePrice float64
	ContinuityLambda                float64
	ContinuityScale                 float64
	RecencyHalfLifeTokens           float64
	RecencyFloor                    float64
	StableHalfLife                  float64
	StableFloor                     float64
	// AgeBandSteps prices ages at geometric bands per doubling; 0 is exact.
	AgeBandSteps int
	// ContinuityMultiplier in [0, 1] scales the continuity term.
	ContinuityMultiplier float64
}

// Search bounds the label search and sets the hysteresis tolerance.
type Search struct {
	TokenBucket      int
	ContinuityBucket float64
	FidelityBucket   float64
	// LabelCeiling bounds the labels kept at one state; past it the solve
	// takes the minimum-token cut.
	LabelCeiling int
	// AdoptEpsilon is the score a new layout must gain over the carried one.
	AdoptEpsilon float64
	// Certificate tries to prove keeping the carried layout before searching.
	Certificate bool
}

// Input is one solve.
type Input struct {
	Leaves    []Leaf
	Summaries []Summary
	Budget    Budget
	Policy    Policy
	Search    Search
	// Prior is the accepted layout, nil on a first compile.
	Prior *Presentation
	// Cache is the provider cache reference, nil when none applies.
	Cache *CacheRef
}

// Path names how the selection was reached.
type Path string

const (
	PathCertificate Path = "certificate" // the carried layout, proved within epsilon
	PathCarried     Path = "carried"     // the carried layout, kept within epsilon after search
	PathSearch      Path = "search"      // the pool's best after search
	PathCeiling     Path = "ceiling"     // label ceiling hit: minimum-token cut
	PathExhausted   Path = "exhausted"   // no cut fits the walls: minimum-token (or media) cut
)

// Score is a cut's terms. Total = Fidelity + Budget + CacheCost + ContinuityCost.
type Score struct {
	Tokens         int
	MediaBytes     int64
	Fidelity       float64
	Budget         float64
	CacheChurn     float64
	Continuity     float64
	CacheCost      float64
	ContinuityCost float64
	Total          float64
}

// Certificate reports a budget-tangent proof attempt.
type Certificate struct {
	Passed       bool
	LowerBound   float64
	CarriedScore float64
	Passes       int
}

// Diagnostics explains a selection.
type Diagnostics struct {
	Path     Path
	Selected Score
	// Best is the pool's best; it differs from Selected when hysteresis kept
	// the carried layout.
	Best Score
	// Carried is the best cut that keeps every prior leaf as presented, when
	// one was in the pool.
	Carried            *Score
	Certificate        *Certificate
	Candidates         int
	Labels             int
	MaxLabelsAtState   int
	CacheFloor         float64
	ContinuityFloor    float64
	ApproximationBound float64
	// Bounded is false when the media wall left a pruned path's error
	// unaccounted.
	Bounded       bool
	MinTokens     int
	MinMediaBytes int64
}

// Result is the selection: a level per leaf (parallel to Input.Leaves) and
// the units to render in order.
type Result struct {
	Levels      []int
	Units       []Unit
	Exhausted   bool
	Diagnostics Diagnostics
}

// DefaultPolicy has age bands at 4 per doubling and the cache prices of a
// 1-hour prompt cache, read at 0.1 and written at 2 times the input price.
func DefaultPolicy() Policy {
	return Policy{
		Alpha: 0.7, BudgetLowRatio: 0.6, BudgetHighRatio: 0.85,
		BudgetUnderLambda: 1000, BudgetOverLambda: 4000,
		CacheLambda: 1, CacheScale: 100_000, CacheReadPrice: 0.1, CacheWritePrice: 2,
		ContinuityLambda: 1, ContinuityScale: 100_000,
		RecencyHalfLifeTokens: 100_000, RecencyFloor: 0.2,
		StableHalfLife: 16, StableFloor: 0.25,
		AgeBandSteps: 4, ContinuityMultiplier: 1,
	}
}

// DefaultSearch is the standard grid, label ceiling and epsilon.
func DefaultSearch() Search {
	return Search{
		TokenBucket: 50_000, ContinuityBucket: 50_000, FidelityBucket: 100_000,
		LabelCeiling: 100_000, AdoptEpsilon: 3000, Certificate: true,
	}
}
