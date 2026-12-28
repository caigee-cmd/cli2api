package executor

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

// projectCoreCandidate builds the core/route candidate for one item that
// already passed the pool's readiness filters. It is the single projection the
// live pick scores, so tests replay exactly what production sees.
func (p *Pool) projectCoreCandidate(item Item, q RouteQuery, now time.Time, coreStrat route.Strategy) route.Candidate {
	return p.projectCoreCandidatePtr(&item, &q, now, coreStrat)
}

// projectCoreCandidatePtr is the hot-path projection: Item and RouteQuery are
// large, so the per-candidate loop passes pointers instead of copying both
// values on every account.
func (p *Pool) projectCoreCandidatePtr(item *Item, q *RouteQuery, now time.Time, coreStrat route.Strategy) route.Candidate {
	// Fill only the fields this strategy consumes: FEFO expiry/family are FEFO
	// only, live health samples and the credit boost are Adaptive / AggPriority
	// only. Both cost a per-candidate scan or map lookup that the other
	// strategies never read.
	needFEFO := coreStrat == route.StrategyFEFO
	needAdaptive := coreStrat == route.StrategyAdaptive || coreStrat == route.StrategyAggPriority
	c := candidateFromRoutableItem(item, q, now, needFEFO)
	if needAdaptive {
		attachAdaptiveSample(&c, p, item, q, now)
		// R28's expiring-credit urgency only reaches the live pick here:
		// SelectStateful scores Adaptive / AggPriority candidates through
		// AdaptiveScoreWithQuota, which reads Candidate.QuotaBoost.
		c.QuotaBoost = adaptiveQuotaBoostPtr(item, q, now)
	}
	return c
}

// pickViaCoreLocked selects among cand indices through core/route.SelectStateful.
// Must run under p.mu. Caller has already applied readiness / region / FEFO
// filters to cand. Live final pick always uses SelectStateful for mapped
// strategies (exclusive core/route; no dual-stack observe).
func (p *Pool) pickViaCoreLocked(items []Item, cand []int, q RouteQuery, strategy, key string) Item {
	now := time.Now()
	coreStrat, ok := coreRouteStrategy(strategy)
	if !ok {
		coreStrat = route.StrategyRoundRobin
	}
	cands := p.coreCands[:0]
	if cap(cands) < len(cand) {
		cands = make([]route.Candidate, 0, len(cand))
	}
	priorityOrdered := coreStrat == route.StrategyAggPriority && q.PriorityResolver != nil
	if priorityOrdered {
		q.WeightResolver = nil // within a tier use account weights, not member weights
	}
	for _, idx := range cand {
		c := p.projectCoreCandidatePtr(&items[idx], &q, now, coreStrat)
		if priorityOrdered {
			c.AggPriority = p.priorities[idx]
		}
		cands = append(cands, c)
	}
	p.coreCands = cands
	roll := 0.0
	if coreStrat == route.StrategyAdaptive || coreStrat == route.StrategyAggPriority {
		roll = adaptiveRandFloat64()
		p.lastAdaptiveRoll = roll
	}
	st := route.State{
		LastID:       p.lastPicked[key],
		LatchRegion:  p.lastRegion[key],
		AdaptiveRoll: roll,
	}
	if p.weightCounter != nil && p.weightCounter[key] != nil {
		// Hand the pool-owned counter map directly to SelectStateful; the pick
		// runs under p.mu and no other goroutine observes it. This avoids
		// copying the map (and its buckets) on every weighted pick.
		st.Counters = p.weightCounter[key]
	}
	// Region already applied to cand; Select skip-latches when single-region.
	picked, err := route.SelectStateful(route.Query{
		Provider: q.ProviderFilter,
		Model:    q.PublicModel,
		Prefer:   q.PreferAccount,
		Strategy: coreStrat,
	}, cands, &st)
	if err != nil {
		return items[cand[successorIndexIdx(items, cand, p.lastPicked[key])]]
	}
	if st.Counters != nil {
		if p.weightCounter == nil {
			p.weightCounter = map[string]map[string]int64{}
		}
		p.weightCounter[key] = st.Counters
	}
	if st.LatchRegion != "" {
		p.lastRegion[key] = st.LatchRegion
	}
	for _, idx := range cand {
		if items[idx].ID == picked.ID {
			return items[idx]
		}
	}
	return items[cand[0]]
}
