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

// candidateFromItem projects a Pool Item into a core/route.Candidate snapshot.
func candidateFromItem(item Item, q RouteQuery, now time.Time) route.Candidate {
	ready := true
	if item.Ready != nil {
		ready = *item.Ready
	}
	model := effectiveModel(item, q)
	expiry, _ := fefoExpiry(item, model, now)
	return route.Candidate{
		ID:             item.ID,
		Provider:       item.Provider,
		Region:         item.Region,
		Ready:          ready,
		InFlight:       item.InFlight,
		MaxInFlight:    item.MaxInFlight,
		DownUntilOK:    !itemDown(item, now) && !itemModelDown(item, q, now),
		ScheduleClosed: !itemScheduleOpen(item, now),
		HasModel:       itemHasModel(item, model),
		Priority:       routeItemWeight(item, q),
		ProviderFamily: accounts.NormalizeProviderFamily(item.Provider),
		FEFOExpiry:     expiry,
	}
}
