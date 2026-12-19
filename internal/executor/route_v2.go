package executor

import (
	"math/rand"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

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
	// Fill only the fields this strategy consumes: FEFO expiry/family are FEFO
	// only, live health samples are Adaptive / AggPriority only. Both cost a
	// per-candidate scan or map lookup that the other strategies never read.
	needFEFO := coreStrat == route.StrategyFEFO
	needAdaptive := coreStrat == route.StrategyAdaptive || coreStrat == route.StrategyAggPriority
	cands := p.coreCands[:0]
	if cap(cands) < len(cand) {
		cands = make([]route.Candidate, 0, len(cand))
	}
	for _, idx := range cand {
		item := items[idx]
		c := candidateFromRoutableItem(item, q, now, needFEFO)
		if needAdaptive {
			attachAdaptiveSample(&c, p, item, q, now)
		}
		if strategy == AggregationStrategyPriority && q.PriorityResolver != nil {
			c.AggPriority = q.PriorityResolver(item)
			// Match in-tier adaptive: drop WeightResolver so Priority is account weight.
			c.Priority = routeItemWeight(item, RouteQuery{
				PublicModel:   q.PublicModel,
				ModelResolver: q.ModelResolver,
			})
		}
		cands = append(cands, c)
	}
	p.coreCands = cands
	roll := rand.Float64()
	p.lastAdaptiveRoll = roll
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

func useCoreRouteLive(strategy string) bool {
	_, ok := coreRouteStrategy(strategy)
	return ok
}
