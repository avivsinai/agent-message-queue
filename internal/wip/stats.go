package wip

import (
	"math"
	"slices"
	"sort"
	"time"
)

// WaitSample is one completed or right-censored wait observation for Kaplan–Meier.
type WaitSample struct {
	Wait     time.Duration
	Censored bool // true when item is still waiting at age Wait
}

// KaplanMeierMedian computes the right-censored median wait over samples.
//
// Items still waiting (Censored == true) stay in the risk set up to their
// current age, so stalled queues register congestion before any completion
// occurs while a single forgotten outlier cannot move the median.
//
// When more than half the probability mass remains censored past the last
// observed completion (including the 0-completion total outage case), the
// remaining survival mass is redistributed uniformly across the surviving
// censored ages (Efron's redistribute-to-the-right lower bound), preserving
// both immediate outage detection and a 50% outlier breakdown point.
func KaplanMeierMedian(samples []WaitSample) (time.Duration, bool) {
	if len(samples) == 0 {
		return 0, false
	}

	sorted := make([]WaitSample, len(samples))
	copy(sorted, samples)
	for i := range sorted {
		if sorted[i].Wait < 0 {
			sorted[i].Wait = 0
		}
	}
	// Sort ascending by Wait; at identical times, observed events (Censored=false)
	// precede censored observations per standard Kaplan–Meier convention.
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Wait != sorted[j].Wait {
			return sorted[i].Wait < sorted[j].Wait
		}
		return !sorted[i].Censored && sorted[j].Censored
	})

	n := len(sorted)
	atRisk := n
	surv := 1.0
	hasHitHalf := false
	hitHalfTime := time.Duration(0)
	lastEventTime := time.Duration(0)
	hasEvent := false

	const eps = 1e-12

	for i := 0; i < n; {
		t := sorted[i].Wait
		events := 0
		censored := 0
		for i < n && sorted[i].Wait == t {
			if sorted[i].Censored {
				censored++
			} else {
				events++
			}
			i++
		}
		if events > 0 && atRisk > 0 {
			prevSurv := surv
			surv *= float64(atRisk-events) / float64(atRisk)
			lastEventTime = t
			hasEvent = true

			if prevSurv > 0.5+eps && surv < 0.5-eps {
				return t, true
			}
			if math.Abs(surv-0.5) <= eps {
				hasHitHalf = true
				hitHalfTime = t
			} else if hasHitHalf && surv < 0.5-eps {
				return hitHalfTime + (t-hitHalfTime)/2, true
			}
		}
		atRisk -= events + censored
	}

	// Survival never dropped strictly below 0.5: remaining probability mass
	// sits in right-censored items that survived past the last observed event.
	var tailCensored []time.Duration
	for _, s := range sorted {
		if s.Censored && (!hasEvent || s.Wait >= lastEventTime) {
			tailCensored = append(tailCensored, s.Wait)
		}
	}
	if hasHitHalf {
		if len(tailCensored) > 0 {
			return hitHalfTime + (tailCensored[0]-hitHalfTime)/2, true
		}
		return hitHalfTime, true
	}
	if len(tailCensored) == 0 {
		// Defensive fallback if all remaining observations were censored before lastEventTime.
		return lastEventTime, true
	}

	// Redistribute remaining survival mass `surv` (>= 0.5) equally across tailCensored.
	// Find the censoring age at which cumulative redistributed drop reaches (surv - 0.5).
	m := len(tailCensored)
	frac := (surv - 0.5) / surv // in [0, 0.5]
	pos := frac * float64(m)
	idx := int(math.Floor(pos))
	if idx >= m {
		idx = m - 1
	}
	// If pos falls cleanly on an integer boundary (e.g. 0 completions, even m),
	// average the two middle observations for exact symmetry with sample median.
	if idx > 0 && math.Abs(pos-float64(idx)) <= eps {
		return tailCensored[idx-1] + (tailCensored[idx]-tailCensored[idx-1])/2, true
	}
	return tailCensored[idx], true
}

// Quantile returns the p-quantile (p ∈ [0, 1]) of vals using type-7 linear
// interpolation without mutating vals.
func Quantile(vals []time.Duration, p float64) (time.Duration, bool) {
	if len(vals) == 0 {
		return 0, false
	}
	if p <= 0 {
		p = 0
	} else if p >= 1 {
		p = 1
	}
	sorted := slices.Clone(vals)
	slices.Sort(sorted)
	if len(sorted) == 1 {
		return sorted[0], true
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo], true
	}
	frac := pos - float64(lo)
	interp := float64(sorted[lo]) + frac*float64(sorted[hi]-sorted[lo])
	return time.Duration(math.Round(interp)), true
}

// WilsonLowerBound returns the one-sided Wilson score lower bound for
// successes/total at normal quantile z (e.g. WilsonZ80 for 80% one-sided).
func WilsonLowerBound(successes, total int, z float64) float64 {
	if total <= 0 || successes <= 0 {
		return 0
	}
	if successes > total {
		successes = total
	}
	if z < 0 {
		z = 0
	}
	n := float64(total)
	p := float64(successes) / n
	z2 := z * z
	denom := 1.0 + z2/n
	center := p + z2/(2.0*n)
	rad := (p*(1.0-p) + z2/(4.0*n)) / n
	if rad < 0 {
		rad = 0
	}
	lower := (center - z*math.Sqrt(rad)) / denom
	return clampFloat(lower, 0, 1)
}

// PressureFromUtil maps implied utilization u ∈ [0, 1] and aggressiveness
// target α ∈ (0, 1) to normalized pressure x ∈ [-1, 1]:
//
//	x(u) = (u - α) / (1 - α)   if u ≥ α   (overload: [0, 1])
//	x(u) = (u - α) / α         if u < α   (headroom: [-1, 0))
func PressureFromUtil(u, alpha float64) float64 {
	u = clampFloat(u, 0, 1)
	alpha = clampAlpha(alpha)
	if u >= alpha {
		return clampFloat((u-alpha)/(1.0-alpha), 0, 1)
	}
	return clampFloat((u-alpha)/alpha, -1, 0)
}

func clampAlpha(alpha float64) float64 {
	if math.IsNaN(alpha) || math.IsInf(alpha, 0) {
		return ProfileAggressive.Alpha()
	}
	return clampFloat(alpha, minAlpha, maxAlpha)
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Clone returns a deep copy of DurationRing ensuring Cap is set.
func (r DurationRing) Clone(defaultCap int) DurationRing {
	c := r.Cap
	if c <= 0 {
		c = defaultCap
	}
	vals := slices.Clone(r.Values)
	if len(vals) > c {
		vals = vals[len(vals)-c:]
	}
	return DurationRing{Cap: c, Values: vals}
}

// Push appends d, evicting the oldest entry when at capacity.
func (r *DurationRing) Push(d time.Duration, defaultCap int) {
	if r.Cap <= 0 {
		r.Cap = defaultCap
	}
	if d < 0 {
		d = 0
	}
	r.Values = append(r.Values, d)
	if len(r.Values) > r.Cap {
		r.Values = r.Values[len(r.Values)-r.Cap:]
	}
}

// Median returns the Q_50 of values in the ring.
func (r DurationRing) Median() (time.Duration, bool) {
	return Quantile(r.Values, 0.5)
}

// Clone returns a deep copy of BoolRing ensuring Cap is set.
func (r BoolRing) Clone(defaultCap int) BoolRing {
	c := r.Cap
	if c <= 0 {
		c = defaultCap
	}
	vals := slices.Clone(r.Values)
	if len(vals) > c {
		vals = vals[len(vals)-c:]
	}
	return BoolRing{Cap: c, Values: vals}
}

// Push appends v, evicting the oldest entry when at capacity.
func (r *BoolRing) Push(v bool, defaultCap int) {
	if r.Cap <= 0 {
		r.Cap = defaultCap
	}
	r.Values = append(r.Values, v)
	if len(r.Values) > r.Cap {
		r.Values = r.Values[len(r.Values)-r.Cap:]
	}
}

// TrueCount returns the number of true entries in the ring.
func (r BoolRing) TrueCount() int {
	n := 0
	for _, v := range r.Values {
		if v {
			n++
		}
	}
	return n
}

// Clone returns a deep copy of StringRing ensuring Cap is set.
func (r StringRing) Clone(defaultCap int) StringRing {
	c := r.Cap
	if c <= 0 {
		c = defaultCap
	}
	vals := slices.Clone(r.Values)
	if len(vals) > c {
		vals = vals[len(vals)-c:]
	}
	return StringRing{Cap: c, Values: vals}
}

// Contains reports whether id is present in the ring.
func (r StringRing) Contains(id string) bool {
	return slices.Contains(r.Values, id)
}

// Add appends id if not already present, evicting the oldest entry when full.
// Returns true if id was newly added.
func (r *StringRing) Add(id string, defaultCap int) bool {
	if id == "" {
		return true
	}
	if r.Cap <= 0 {
		r.Cap = defaultCap
	}
	if slices.Contains(r.Values, id) {
		return false
	}
	r.Values = append(r.Values, id)
	if len(r.Values) > r.Cap {
		r.Values = r.Values[len(r.Values)-r.Cap:]
	}
	return true
}

// NewBlockMinBaseline returns a baseline configured with default block sizes.
func NewBlockMinBaseline() BlockMinBaseline {
	return BlockMinBaseline{
		BlockSize: WaitWindowCap,
		MaxBlocks: BaselineBlockCap,
	}
}

// Clone returns a deep copy of BlockMinBaseline with valid defaults.
func (b BlockMinBaseline) Clone() BlockMinBaseline {
	bs := b.BlockSize
	if bs <= 0 {
		bs = WaitWindowCap
	}
	mb := b.MaxBlocks
	if mb <= 0 {
		mb = BaselineBlockCap
	}
	blocks := slices.Clone(b.Blocks)
	if len(blocks) > mb {
		blocks = blocks[len(blocks)-mb:]
	}
	return BlockMinBaseline{
		BlockSize:    bs,
		MaxBlocks:    mb,
		CurrentBlock: slices.Clone(b.CurrentBlock),
		Blocks:       blocks,
		ColdMin:      b.ColdMin,
	}
}

// Observe records a completed wait into the baseline unless frozen.
// When CurrentBlock reaches BlockSize, its median is pushed into Blocks.
func (b *BlockMinBaseline) Observe(d time.Duration, frozen bool) {
	if b.BlockSize <= 0 {
		b.BlockSize = WaitWindowCap
	}
	if b.MaxBlocks <= 0 {
		b.MaxBlocks = BaselineBlockCap
	}
	if d < 0 {
		d = 0
	}
	// Once an initial baseline is established (either ≥1 full block or ≥3 samples),
	// freeze updates during active congestion so congestion cannot normalize itself.
	if frozen && (len(b.Blocks) > 0 || len(b.CurrentBlock) >= 3) {
		return
	}
	b.CurrentBlock = append(b.CurrentBlock, d)
	if len(b.Blocks) == 0 && len(b.CurrentBlock) >= 3 {
		if q25, ok := Quantile(b.CurrentBlock, 0.25); ok && (b.ColdMin == 0 || q25 < b.ColdMin) {
			b.ColdMin = q25
		}
	}
	if len(b.CurrentBlock) >= b.BlockSize {
		if med, ok := Quantile(b.CurrentBlock, 0.5); ok {
			if len(b.Blocks) == 0 && b.ColdMin > 0 && b.ColdMin < med {
				med = b.ColdMin
			}
			b.Blocks = append(b.Blocks, med)
			if len(b.Blocks) > b.MaxBlocks {
				b.Blocks = b.Blocks[len(b.Blocks)-b.MaxBlocks:]
			}
		}
		b.CurrentBlock = nil
		b.ColdMin = 0
	}
}

// Value returns the rolling minimum across completed block medians, or the
// non-rising cold-start lower-envelope median before the first full block closes.
func (b BlockMinBaseline) Value() (time.Duration, bool) {
	if len(b.Blocks) > 0 {
		minVal := b.Blocks[0]
		for _, v := range b.Blocks[1:] {
			if v < minVal {
				minVal = v
			}
		}
		return minVal, true
	}
	if b.ColdMin > 0 {
		return b.ColdMin, true
	}
	if len(b.CurrentBlock) > 0 {
		return Quantile(b.CurrentBlock, 0.5)
	}
	return 0, false
}
