package executor

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

// coreRouteStrategy maps Pool / aggregation strategy names onto core/route.
// Unknown strategies return false so callers can fall back.
func coreRouteStrategy(strategy string) (route.Strategy, bool) {
	if strategy == AggregationStrategyPriority {
		return route.StrategyAggPriority, true
	}
	switch NormalizeRoutingStrategy(strategy) {
	case RoutingStrategyLeastBusy:
		return route.StrategyLeastBusy, true
	case RoutingStrategyFillFirst, RoutingStrategyPrimary:
		return route.StrategyFillFirst, true
	case RoutingStrategyWeightedRoundRobin, RoutingStrategyBalanced:
		return route.StrategyWRR, true
	case RoutingStrategyRoundRobin:
		return route.StrategyRoundRobin, true
	case RoutingStrategyFEFO:
		return route.StrategyFEFO, true
	case RoutingStrategyAdaptive:
		return route.StrategyAdaptive, true
	default:
		return route.StrategyPriority, false
	}
}

// candidateFromRoutableItem projects an item that already passed the pool's
// routeMatches / cooldown / saturation / schedule filters in pickRouteLocked.
// SelectStateful re-checks admissibility on the projection, so the checks the
// pool just performed are stamped true instead of recomputed (recomputing
// repeats model normalization and schedule evaluation for every candidate).
func candidateFromRoutableItem(item *Item, q *RouteQuery, now time.Time, needFEFO bool) route.Candidate {
	c := route.Candidate{
		ID:          item.ID,
		Provider:    item.Provider,
		Region:      item.Region,
		Ready:       true,
		InFlight:    item.InFlight,
		MaxInFlight: item.MaxInFlight,
		DownUntilOK: true,
		HasModel:    true,
		Priority:    routeItemWeightPtr(item, q),
	}
	if needFEFO {
		model := effectiveModel(*item, *q)
		c.FEFOExpiry, _ = fefoExpiry(*item, model, now)
		c.ProviderFamily = accounts.NormalizeProviderFamily(item.Provider)
		c.FEFORemaining, c.FEFORemainingKnown = fefoQuotaRemaining(*item)
		c.FEFOResetAt = fefoQuotaResetAt(*item, now)
	}
	return c
}
