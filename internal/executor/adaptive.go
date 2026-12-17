package executor

import (
	"math/rand"
	"sort"
	"strings"
	"time"
)

// Adaptive routing (Bifrost / Kong-inspired): one pick mode that scores live
// traffic instead of a laundry list of static strategies.
//
// Priority of signals (higher = more influence on demotion):
//  1. Error EMA — recent classified failures
//  2. Latency EMA — TTFB vs peer median (token-shape proxy without token counts)
//  3. Utilization — soft in-flight / max_inflight penalty
//
// Selection is weighted-random with a small exploration floor so recovering
// accounts keep getting probed (OpenRouter / Bifrost recovery share).
//
// Samples are keyed by account|model so a flaky glm does not demote deepseek
// on the same personal account. Account-scoped failures (auth / quota) use the
// bare account key and still demote every model on that account.

const (
	adaptiveEMAAlpha      = 0.35
	adaptiveErrorWeight   = 0.85
	adaptiveLatencyWeight = 0.35
	adaptiveUtilWeight    = 0.25
	adaptiveExploreFloor  = 0.08 // share of total weight reserved for uniform probe
	adaptiveLatencySlack  = 1.4  // only penalize when slower than peerMedian * slack
	adaptiveSampleTTL     = 15 * time.Minute
)

// adaptiveSample is the live health of one account[/model] for adaptive pick.
type adaptiveSample struct {
	errorEMA   float64 // 0..1, higher = worse
	latencyEMA float64 // milliseconds TTFB
	samples    int
	updatedAt  time.Time
}

func adaptiveKey(accountID, model string) string {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return ""
	}
	model = cooldownModelKey(model)
	if model == "" {
		return accountID
	}
	return accountID + "|" + model
}

func adaptiveRouteModel(item Item, q RouteQuery) string {
	if q.ModelResolver != nil {
		if model := strings.TrimSpace(q.ModelResolver(item)); model != "" {
			return cooldownModelKey(model)
		}
	}
	return cooldownModelKey(q.PublicModel)
}

// lookupAdaptiveSample prefers the model-scoped sample, then folds in a worse
// account-wide error EMA (auth/quota) so credential failure still demotes.
func lookupAdaptiveSample(samples map[string]*adaptiveSample, accountID, model string) *adaptiveSample {
	if len(samples) == 0 || strings.TrimSpace(accountID) == "" {
		return nil
	}
	modelSample := samples[adaptiveKey(accountID, model)]
	accountSample := samples[adaptiveKey(accountID, "")]
	if modelSample == nil {
		return accountSample
	}
	if accountSample == nil || accountSample.errorEMA <= modelSample.errorEMA {
		return modelSample
	}
	merged := *modelSample
	merged.errorEMA = accountSample.errorEMA
	if accountSample.samples > merged.samples {
		merged.samples = accountSample.samples
	}
	return &merged
}

func (p *Pool) ensureAdaptiveLocked() {
	if p.adaptive == nil {
		p.adaptive = map[string]*adaptiveSample{}
	}
}

// recordAdaptiveSuccessLocked updates the route after a healthy response.
// ttfbMs <= 0 leaves the latency EMA untouched. Caller must hold p.mu.
func (p *Pool) recordAdaptiveSuccessLocked(accountID, model string, ttfbMs int) {
	if p == nil {
		return
	}
	key := adaptiveKey(accountID, model)
	if key == "" {
		return
	}
	p.ensureAdaptiveLocked()
	now := time.Now()
	sample := p.adaptive[key]
	if sample == nil {
		sample = &adaptiveSample{}
		p.adaptive[key] = sample
	}
	sample.errorEMA = sample.errorEMA*(1-adaptiveEMAAlpha) + 0*adaptiveEMAAlpha
	if ttfbMs > 0 {
		lat := float64(ttfbMs)
		if sample.samples == 0 || sample.latencyEMA <= 0 {
			sample.latencyEMA = lat
		} else {
			sample.latencyEMA = sample.latencyEMA*(1-adaptiveEMAAlpha) + lat*adaptiveEMAAlpha
		}
	}
	sample.samples++
	sample.updatedAt = now
}

// recordAdaptiveFailureLocked updates the route after a classified failure.
// Caller must hold p.mu. Empty model records an account-wide demotion.
func (p *Pool) recordAdaptiveFailureLocked(accountID, model string) {
	if p == nil {
		return
	}
	key := adaptiveKey(accountID, model)
	if key == "" {
		return
	}
	p.ensureAdaptiveLocked()
	now := time.Now()
	sample := p.adaptive[key]
	if sample == nil {
		sample = &adaptiveSample{}
		p.adaptive[key] = sample
	}
	sample.errorEMA = sample.errorEMA*(1-adaptiveEMAAlpha) + 1*adaptiveEMAAlpha
	sample.samples++
	sample.updatedAt = now
}

// ObserveAdaptiveLatency folds TTFB into the latency EMA without counting
// another success sample (MarkOK already recorded success).
func (p *Pool) ObserveAdaptiveLatency(accountID, model string, ttfbMs int) {
	if p == nil || ttfbMs <= 0 || strings.TrimSpace(accountID) == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := adaptiveKey(accountID, model)
	p.ensureAdaptiveLocked()
	sample := p.adaptive[key]
	if sample == nil {
		sample = &adaptiveSample{samples: 1}
		p.adaptive[key] = sample
	}
	lat := float64(ttfbMs)
	if sample.latencyEMA <= 0 {
		sample.latencyEMA = lat
	} else {
		sample.latencyEMA = sample.latencyEMA*(1-adaptiveEMAAlpha) + lat*adaptiveEMAAlpha
	}
	sample.updatedAt = time.Now()
}

// adaptiveSnapshot copies live health samples for seat scoring outside PickRoute.
func (p *Pool) adaptiveSnapshot() map[string]*adaptiveSample {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.adaptive) == 0 {
		return nil
	}
	out := make(map[string]*adaptiveSample, len(p.adaptive))
	for key, sample := range p.adaptive {
		if sample == nil {
			continue
		}
		cp := *sample
		out[key] = &cp
	}
	return out
}

// AdaptiveViews returns a console-safe copy of adaptive samples.
func (p *Pool) AdaptiveViews() []AdaptiveSampleView {
	samples := p.adaptiveSnapshot()
	if len(samples) == 0 {
		return nil
	}
	out := make([]AdaptiveSampleView, 0, len(samples))
	for key, sample := range samples {
		view := AdaptiveSampleView{
			Key: key, ErrorEMA: sample.errorEMA, LatencyEMA: sample.latencyEMA, Samples: sample.samples,
		}
		if !sample.updatedAt.IsZero() {
			view.UpdatedAt = sample.updatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func peerLatencyMedian(available []Item, samples map[string]*adaptiveSample, q RouteQuery) float64 {
	if len(available) == 0 {
		return 0
	}
	cand := make([]int, len(available))
	for i := range available {
		cand[i] = i
	}
	return peerLatencyMedianIdx(available, cand, samples, q)
}

func peerLatencyMedianIdx(items []Item, cand []int, samples map[string]*adaptiveSample, q RouteQuery) float64 {
	vals := make([]float64, 0, len(cand))
	now := time.Now()
	for _, idx := range cand {
		item := items[idx]
		s := lookupAdaptiveSample(samples, item.ID, adaptiveRouteModel(item, q))
		if s == nil || s.latencyEMA <= 0 || s.samples == 0 {
			continue
		}
		if !s.updatedAt.IsZero() && now.Sub(s.updatedAt) > adaptiveSampleTTL {
			continue
		}
		vals = append(vals, s.latencyEMA)
	}
	if len(vals) == 0 {
		return 0
	}
	sort.Float64s(vals)
	return vals[len(vals)/2]
}

func adaptiveScoreWeight(item Item, sample *adaptiveSample, peerMedian float64, q RouteQuery) float64 {
	base := float64(routeItemWeight(item, q))
	if base < 1 {
		base = 1
	}
	errorEMA := 0.0
	latencyEMA := 0.0
	if sample != nil && sample.samples > 0 {
		if sample.updatedAt.IsZero() || time.Since(sample.updatedAt) <= adaptiveSampleTTL {
			errorEMA = sample.errorEMA
			latencyEMA = sample.latencyEMA
		}
	}
	// 1) Error demotion
	w := base * (1 - adaptiveErrorWeight*clamp01(errorEMA))

	// 2) Latency demotion vs peer median (cold start / no peers → no penalty)
	if peerMedian > 0 && latencyEMA > 0 {
		ratio := latencyEMA / (peerMedian * adaptiveLatencySlack)
		if ratio > 1 {
			penalty := clamp01((ratio - 1) / 2) // 1×slack → 0, 3×slack → ~1
			w *= 1 - adaptiveLatencyWeight*penalty
		}
	}

	// 3) Soft utilization (least-connections preference, not a hard gate)
	maxIn := item.MaxInFlight
	if maxIn > 0 && item.InFlight > 0 {
		util := float64(item.InFlight) / float64(maxIn)
		w *= 1 - adaptiveUtilWeight*clamp01(util)
	}
	if w < 0.01 {
		w = 0.01
	}
	return w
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

// pickAdaptiveIdx chooses among ready candidate indices using live scores.
// Must be called with p.mu held.
func (p *Pool) pickAdaptiveIdx(items []Item, cand []int, q RouteQuery, lastID string) Item {
	if len(cand) == 1 {
		return items[cand[0]]
	}
	samples := p.adaptive
	if samples == nil {
		samples = map[string]*adaptiveSample{}
	}
	median := peerLatencyMedianIdx(items, cand, samples, q)
	type scored struct {
		idx    int
		weight float64
	}
	scoredItems := make([]scored, 0, len(cand))
	total := 0.0
	for _, idx := range cand {
		item := items[idx]
		model := adaptiveRouteModel(item, q)
		w := adaptiveScoreWeight(item, lookupAdaptiveSample(samples, item.ID, model), median, q)
		scoredItems = append(scoredItems, scored{idx: idx, weight: w})
		total += w
	}
	if total <= 0 {
		return items[cand[successorIndexIdx(items, cand, lastID)]]
	}
	// Exploration floor: reserve a slice of the probability mass and split it
	// uniformly so recovering / cold accounts keep getting probed.
	explore := total * adaptiveExploreFloor
	perExplore := explore / float64(len(scoredItems))
	adjustedTotal := 0.0
	for i := range scoredItems {
		scoredItems[i].weight = scoredItems[i].weight*(1-adaptiveExploreFloor) + perExplore
		adjustedTotal += scoredItems[i].weight
	}
	r := rand.Float64() * adjustedTotal
	cursor := 0.0
	for _, s := range scoredItems {
		cursor += s.weight
		if r <= cursor {
			return items[s.idx]
		}
	}
	return items[scoredItems[len(scoredItems)-1].idx]
}
