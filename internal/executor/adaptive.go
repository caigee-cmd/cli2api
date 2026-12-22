package executor

import (
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/route"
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
	adaptiveEMAAlpha  = 0.35
	adaptiveSampleTTL = 15 * time.Minute

	// Expiring credits are a use-it-or-lose-it resource. Add a bounded weight
	// only when the provider reports a live package expiry and a fresh positive
	// balance; unknown or stale quota data never changes account priority.
	adaptiveQuotaHorizon      = 14 * 24 * time.Hour
	adaptiveQuotaFreshness    = 24 * time.Hour
	adaptiveQuotaMaxBoost     = 100.0
	adaptiveQuotaMinRemaining = 1.0
)

// adaptiveRandFloat64 is a deterministic test seam for weighted picks/seats.
var adaptiveRandFloat64 = rand.Float64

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
	p.pruneAdaptiveLocked(now)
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
	p.pruneAdaptiveLocked(now)
}

// pruneAdaptiveLocked drops samples older than adaptiveSampleTTL so the map
// cannot grow without bound across long-lived processes. Caller holds p.mu.
func (p *Pool) pruneAdaptiveLocked(now time.Time) {
	if p == nil || len(p.adaptive) == 0 {
		return
	}
	for key, sample := range p.adaptive {
		if sample == nil || sample.updatedAt.IsZero() {
			continue
		}
		if now.Sub(sample.updatedAt) > adaptiveSampleTTL {
			delete(p.adaptive, key)
		}
	}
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
		if s == nil || s.latencyEMA <= 0 || s.samples < route.AdaptiveLatencyMinSamples {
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

// adaptiveQuotaBoost turns near-expiry positive credits into an additive
// scheduling weight. The boost reaches at most adaptiveQuotaMaxBoost at the
// package deadline and decays linearly to zero at the horizon. It is
// deliberately additive: a low-priority account with expiring credits can
// compete for traffic without erasing the operator's base priority.
func adaptiveQuotaBoost(item Item, q RouteQuery, now time.Time) float64 {
	if item.Quota == nil {
		return 0
	}
	model := adaptiveRouteModel(item, q)
	if model == "" || itemServesFreeModel(item, model) {
		return 0
	}
	expiry, depleted := fefoExpiry(item, model, now)
	if depleted || expiry <= 0 {
		return 0
	}
	remaining, known := fefoQuotaRemaining(item)
	if !known || remaining < adaptiveQuotaMinRemaining {
		return 0
	}
	// A stale quota snapshot must not keep a dead account boosted indefinitely.
	fetched, err := time.Parse(time.RFC3339, strings.TrimSpace(item.Quota.FetchedAt))
	if err != nil || now.Sub(fetched) > adaptiveQuotaFreshness {
		return 0
	}
	ttl := time.Unix(expiry, 0).Sub(now)
	if ttl <= 0 || ttl > adaptiveQuotaHorizon {
		return 0
	}
	urgency := 1 - float64(ttl)/float64(adaptiveQuotaHorizon)
	if urgency <= 0 {
		return 0
	}
	return adaptiveQuotaMaxBoost * urgency
}

func adaptiveScoreWeight(item Item, sample *adaptiveSample, peerMedian float64, q RouteQuery) float64 {
	var snap *route.AdaptiveSample
	if sample != nil && sample.samples > 0 {
		fresh := sample.updatedAt.IsZero() || time.Since(sample.updatedAt) <= adaptiveSampleTTL
		snap = &route.AdaptiveSample{
			ErrorEMA: sample.errorEMA, LatencyEMA: sample.latencyEMA,
			Samples: sample.samples, Fresh: fresh,
		}
	}
	return route.AdaptiveScoreWithQuota(routeItemWeight(item, q), item.InFlight, item.MaxInFlight, snap, peerMedian, adaptiveQuotaBoost(item, q, time.Now()))
}

// pickAdaptiveIdx chooses among ready candidate indices using live scores.
// Must be called with p.mu held. The [0,1) roll is stored on p.lastAdaptiveRoll
// so SelectStateful can replay the same AdaptivePickWeighted decision.
func (p *Pool) pickAdaptiveIdx(items []Item, cand []int, q RouteQuery, lastID string) Item {
	roll := adaptiveRandFloat64()
	p.lastAdaptiveRoll = roll
	if len(cand) == 1 {
		return items[cand[0]]
	}
	cands := make([]route.Candidate, 0, len(cand))
	now := time.Now()
	for _, idx := range cand {
		cands = append(cands, candidateFromItemAdaptive(p, items[idx], q, now))
	}
	// Keep ID order stable like the cand sort in pickRouteLocked.
	sort.Slice(cands, func(i, j int) bool { return cands[i].ID < cands[j].ID })
	picked := route.AdaptivePickWeighted(cands, lastID, roll)
	for _, idx := range cand {
		if items[idx].ID == picked.ID {
			return items[idx]
		}
	}
	return items[cand[successorIndexIdx(items, cand, lastID)]]
}

func candidateFromItemAdaptive(p *Pool, item Item, q RouteQuery, now time.Time) route.Candidate {
	c := candidateFromItem(item, q, now)
	c.QuotaBoost = adaptiveQuotaBoost(item, q, now)
	attachAdaptiveSample(&c, p, item, q, now)
	return c
}

// attachAdaptiveSample adds the live health sample. Only Adaptive and
// AggPriority consume Candidate.Adaptive; other strategies skip the model
// normalization and map lookups entirely.
func attachAdaptiveSample(c *route.Candidate, p *Pool, item Item, q RouteQuery, now time.Time) {
	model := adaptiveRouteModel(item, q)
	if s := lookupAdaptiveSample(p.adaptive, item.ID, model); s != nil && s.samples > 0 {
		fresh := s.updatedAt.IsZero() || now.Sub(s.updatedAt) <= adaptiveSampleTTL
		c.Adaptive = &route.AdaptiveSample{
			ErrorEMA: s.errorEMA, LatencyEMA: s.latencyEMA,
			Samples: s.samples, Fresh: fresh,
		}
	}
}
