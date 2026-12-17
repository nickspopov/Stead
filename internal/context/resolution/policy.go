package resolution

import (
	"errors"
	"math"
)

const maxAgeBandSteps = 64

var bandEdgeTables = func() [][]float64 {
	tables := make([][]float64, maxAgeBandSteps+1)
	for steps := 1; steps <= maxAgeBandSteps; steps++ {
		edges := make([]float64, steps)
		for k := range edges {
			edges[k] = math.Pow(2, float64(k)/float64(steps))
		}
		tables[steps] = edges
	}
	return tables
}()

// bandedAge is the lower edge of the geometric band age falls in, with
// steps bands per doubling. Ages below 1 and steps of 0 are returned as is.
func bandedAge(age float64, steps int) float64 {
	if steps <= 0 || !(age >= 1) || math.IsInf(age, 0) {
		return age
	}
	exponent := math.Min(1023, math.Floor(math.Log2(age)))
	octave := math.Pow(2, exponent)
	if octave > age {
		octave /= 2
	} else if octave*2 <= age {
		octave *= 2
	}
	edges := bandEdgeTables[steps]
	ratio := age / octave
	k := len(edges) - 1
	for k > 0 && edges[k] > ratio {
		k--
	}
	return octave * edges[k]
}

func validate(p Policy, s Search) error {
	for _, v := range []float64{p.Alpha, p.BudgetUnderLambda, p.BudgetOverLambda, p.CacheLambda,
		p.CacheReadPrice, p.CacheWritePrice, p.ContinuityLambda} {
		if !(v >= 0) || math.IsInf(v, 0) {
			return errors.New("resolution: policy weights and prices must be finite and non-negative")
		}
	}
	for _, v := range []float64{p.CacheScale, p.ContinuityScale, p.RecencyHalfLifeTokens, p.StableHalfLife} {
		if !(v > 0) || math.IsInf(v, 0) {
			return errors.New("resolution: policy scales and half-lives must be finite and positive")
		}
	}
	for _, v := range []float64{p.BudgetLowRatio, p.BudgetHighRatio, p.RecencyFloor, p.StableFloor, p.ContinuityMultiplier} {
		if !(v >= 0 && v <= 1) {
			return errors.New("resolution: policy ratios, floors and the continuity multiplier must be in [0, 1]")
		}
	}
	if p.BudgetLowRatio > p.BudgetHighRatio {
		return errors.New("resolution: budget low ratio exceeds high ratio")
	}
	if p.AgeBandSteps < 0 || p.AgeBandSteps > maxAgeBandSteps {
		return errors.New("resolution: age band steps must be in [0, 64]")
	}
	if s.TokenBucket < 0 || !(s.ContinuityBucket >= 0) || !(s.FidelityBucket >= 0) || s.LabelCeiling <= 0 ||
		!(s.AdoptEpsilon >= 0) || math.IsInf(s.AdoptEpsilon, 0) {
		return errors.New("resolution: search buckets and epsilon must be non-negative and the label ceiling positive")
	}
	return nil
}

func positive(v float64) float64 {
	if v > 0 && !math.IsInf(v, 0) {
		return v
	}
	return 1
}

func clampSalience(v float64) float64 {
	return math.Min(1, math.Max(0.2, v))
}

func budgetPenalty(tokens float64, maxTokens int, p Policy) float64 {
	w := float64(maxTokens)
	low, high := p.BudgetLowRatio*w, p.BudgetHighRatio*w
	under := math.Max(0, low-tokens) / positive(low)
	over := math.Max(0, tokens-high) / positive(w-high)
	return p.BudgetUnderLambda*under*under + p.BudgetOverLambda*over*over
}

func quadratic(excess, scale, lambda float64) float64 {
	x := excess / positive(scale)
	return lambda * x * x
}

// fidelityBase is a leaf's fidelity loss per level.
func fidelityBase(l Leaf, age float64, p Policy) float64 {
	a := bandedAge(math.Max(1, age), p.AgeBandSteps)
	return clampSalience(l.Salience) * math.Pow(a, -p.Alpha) * float64(l.Tokens)
}

// continuityBase is a moved leaf's continuity loss per level of distance.
func continuityBase(l Leaf, prev Presented, currentSeq int64, midpoint float64, p Policy) float64 {
	halfLife := p.RecencyHalfLifeTokens
	var recency float64
	if p.AgeBandSteps > 0 && midpoint >= 8*halfLife {
		recency = p.RecencyFloor
	} else {
		recency = p.RecencyFloor + (1-p.RecencyFloor)*math.Pow(2, -bandedAge(midpoint, p.AgeBandSteps)/halfLife)
	}
	tau := math.Max(0, float64(currentSeq-prev.LastChanged))
	if p.AgeBandSteps > 0 {
		if tau < p.StableHalfLife/2 {
			tau = 0
		} else {
			tau = bandedAge(tau, 1)
		}
	}
	stability := p.StableFloor + (1-p.StableFloor)*math.Pow(2, -tau/p.StableHalfLife)
	return clampSalience(l.Salience) * float64(l.Tokens) * recency * stability
}
