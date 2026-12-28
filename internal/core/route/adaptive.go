package route

import "math"

// Adaptive scoring + weighted pick (Bifrost-inspired). This is the only
// adaptive implementation: the pool's live pick scores candidates through
// AdaptiveScoreWithQuota inside SelectStateful.
const (
	AdaptiveErrorWeight   = 0.85
	AdaptiveLatencyWeight = 0.35
	AdaptiveUtilWeight    = 0.25
	AdaptiveLatencySlack  = 1.4 // only penalize when slower than peerMedian * slack
	AdaptiveExploreFloor  = 0.08
	// AdaptiveLatencyMinSamples ignores TTFB demotion until a seat has enough
	// observations. One cold TLS/prefill sample must not park traffic on a
	// small personal pool.
	AdaptiveLatencyMinSamples = 3
)

// AdaptiveSample is a health snapshot for AdaptiveScore. Fresh=false treats
// the sample as expired (cold start / TTL elapsed).
type AdaptiveSample struct {
	ErrorEMA   float64 // 0..1, higher = worse
	LatencyEMA float64 // milliseconds TTFB
	Samples    int
	Fresh      bool
}

// AdaptiveScore returns the live scheduling weight for one candidate.
// priority is the account weight (floor 1). peerMedian 0 skips latency demotion.
func AdaptiveScore(priority, inFlight, maxInFlight int, sample *AdaptiveSample, peerMedian float64) float64 {
	return AdaptiveScoreWithQuota(priority, inFlight, maxInFlight, sample, peerMedian, 0)
}

// AdaptiveScoreWithQuota is AdaptiveScore plus an additive expiry-urgency
// weight. quotaBoost is zero for callers that do not have trustworthy
// package-expiry data, so the historical score remains byte-for-byte stable.
func AdaptiveScoreWithQuota(priority, inFlight, maxInFlight int, sample *AdaptiveSample, peerMedian, quotaBoost float64) float64 {
	base := float64(priority)
	if quotaBoost > 0 && !math.IsNaN(quotaBoost) && !math.IsInf(quotaBoost, 0) {
		base += quotaBoost
	}
	if base < 1 {
		base = 1
	}
	errorEMA := 0.0
	latencyEMA := 0.0
	if sample != nil && sample.Samples > 0 && sample.Fresh {
		errorEMA = sample.ErrorEMA
		if sample.Samples >= AdaptiveLatencyMinSamples {
			latencyEMA = sample.LatencyEMA
		}
	}
	w := base * (1 - AdaptiveErrorWeight*clamp01(errorEMA))
	if peerMedian > 0 && latencyEMA > 0 {
		ratio := latencyEMA / (peerMedian * AdaptiveLatencySlack)
		if ratio > 1 {
			penalty := clamp01((ratio - 1) / 2)
			w *= 1 - AdaptiveLatencyWeight*penalty
		}
	}
	if maxInFlight > 0 && inFlight > 0 {
		util := float64(inFlight) / float64(maxInFlight)
		w *= 1 - AdaptiveUtilWeight*clamp01(util)
	}
	if w < 0.01 {
		w = 0.01
	}
	return w
}

// AdaptivePickWeighted chooses among cands (ID-sorted admissible set) using
// live AdaptiveScore + exploration floor. roll is in [0,1) from the caller's
// RNG; the same roll and candidate snapshot yield the same pick (shadow parity).
// When total weight is zero, falls back to round-robin from lastID.
func AdaptivePickWeighted(cands []Candidate, lastID string, roll float64) Candidate {
	if len(cands) == 0 {
		return Candidate{}
	}
	if len(cands) == 1 {
		return cands[0]
	}
	median := peerLatencyMedian(cands)
	var stackWeights [64]float64
	var weights []float64
	if len(cands) <= len(stackWeights) {
		weights = stackWeights[:len(cands)]
	} else {
		weights = make([]float64, len(cands))
	}
	total := 0.0
	for i, it := range cands {
		w := AdaptiveScoreWithQuota(it.Priority, it.InFlight, it.MaxInFlight, it.Adaptive, median, it.QuotaBoost)
		weights[i] = w
		total += w
	}
	if total <= 0 {
		return pickRoundRobin(cands, &State{LastID: lastID})
	}
	// Apply the exploration floor in place and sum the adjusted weights. This
	// matches ApplyExploreFloor numerically without allocating a second slice.
	per := total * AdaptiveExploreFloor / float64(len(cands))
	adjustedTotal := 0.0
	for i := range weights {
		weights[i] = weights[i]*(1-AdaptiveExploreFloor) + per
		adjustedTotal += weights[i]
	}
	if roll < 0 {
		roll = 0
	}
	if roll >= 1 {
		roll = 0.999999999999
	}
	r := roll * adjustedTotal
	cursor := 0.0
	for i, w := range weights {
		cursor += w
		if r <= cursor {
			return cands[i]
		}
	}
	return cands[len(cands)-1]
}

func peerLatencyMedian(cands []Candidate) float64 {
	var stackVals [64]float64
	var vals []float64
	if len(cands) <= len(stackVals) {
		vals = stackVals[:0]
	} else {
		vals = make([]float64, 0, len(cands))
	}
	for _, it := range cands {
		s := it.Adaptive
		if s == nil || !s.Fresh || s.Samples < AdaptiveLatencyMinSamples || s.LatencyEMA <= 0 {
			continue
		}
		vals = append(vals, s.LatencyEMA)
	}
	if len(vals) == 0 {
		return 0
	}
	sortFloat64s(vals)
	return vals[len(vals)/2]
}

func sortFloat64s(vals []float64) {
	// Local insertion sort — peer sets are tiny (account pool size).
	for i := 1; i < len(vals); i++ {
		v := vals[i]
		j := i
		for j > 0 && vals[j-1] > v {
			vals[j] = vals[j-1]
			j--
		}
		vals[j] = v
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ApplyExploreFloor mixes a uniform probe mass into weights (Bifrost-style).
func ApplyExploreFloor(weights []float64) []float64 {
	if len(weights) == 0 {
		return weights
	}
	total := 0.0
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return weights
	}
	explore := total * AdaptiveExploreFloor
	per := explore / float64(len(weights))
	out := make([]float64, len(weights))
	for i, w := range weights {
		out[i] = w*(1-AdaptiveExploreFloor) + per
	}
	return out
}

// WeightedOrderWithoutReplacement returns indices into weights ordered by
// successive weighted draws. Each rolls[i] is in [0,1) for the i-th draw;
// len(rolls) may be shorter than len(weights) (remaining keep input order).
func WeightedOrderWithoutReplacement(weights []float64, rolls []float64) []int {
	n := len(weights)
	if n == 0 {
		return nil
	}
	remaining := make([]int, n)
	wcopy := make([]float64, n)
	for i := range weights {
		remaining[i] = i
		wcopy[i] = weights[i]
	}
	out := make([]int, 0, n)
	for len(remaining) > 0 {
		sum := 0.0
		for _, idx := range remaining {
			sum += wcopy[idx]
		}
		if sum <= 0 {
			out = append(out, remaining...)
			break
		}
		roll := 0.0
		if len(rolls) > 0 {
			roll = rolls[0]
			rolls = rolls[1:]
		}
		if roll < 0 {
			roll = 0
		}
		if roll >= 1 {
			roll = 0.999999999999
		}
		r := roll * sum
		cursor := 0.0
		pick := 0
		for i, idx := range remaining {
			cursor += wcopy[idx]
			if r <= cursor {
				pick = i
				break
			}
		}
		out = append(out, remaining[pick])
		remaining = append(remaining[:pick], remaining[pick+1:]...)
	}
	return out
}
