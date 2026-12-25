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
	return candidateFromItemFields(item, q, now, true)
}

// candidateFromRoutableItem projects an item that already passed the pool's
// routeMatches / cooldown / saturation / schedule filters in pickRouteLocked.
// SelectStateful re-checks admissibility on the projection, so the checks the
// pool just performed are stamped true instead of recomputed (recomputing
// repeats model normalization and schedule evaluation for every candidate).
func candidateFromRoutableItem(item Item, q RouteQuery, now time.Time, needFEFO bool) route.Candidate {
	c := route.Candidate{
		ID:          item.ID,
		Provider:    item.Provider,
		Region:      item.Region,
		Ready:       true,
		InFlight:    item.InFlight,
		MaxInFlight: item.MaxInFlight,
		DownUntilOK: true,
		HasModel:    true,
		Priority:    routeItemWeight(item, q),
	}
	if needFEFO {
		model := effectiveModel(item, q)
		c.FEFOExpiry, _ = fefoExpiry(item, model, now)
		c.ProviderFamily = accounts.NormalizeProviderFamily(item.Provider)
		c.FEFORemaining, c.FEFORemainingKnown = fefoQuotaRemaining(item)
		c.FEFOResetAt = fefoQuotaResetAt(item, now)
	}
	return c
}

// candidateFromItemFields fills the Candidate projection. When full is false
// the fields only FEFO consumes (credit-package expiry and provider-family
// grouping) are left zero: building them costs a package scan and a catalog
// lookup per candidate that every other strategy throws away.
func candidateFromItemFields(item Item, q RouteQuery, now time.Time, full bool) route.Candidate {
	ready := true
	if item.Ready != nil {
		ready = *item.Ready
	}
	model := effectiveModel(item, q)
	var expiry int64
	var providerFamily string
	var remaining float64
	var remainingKnown bool
	var resetAt int64
	if full {
		expiry, _ = fefoExpiry(item, model, now)
		providerFamily = accounts.NormalizeProviderFamily(item.Provider)
		remaining, remainingKnown = fefoQuotaRemaining(item)
		resetAt = fefoQuotaResetAt(item, now)
	}
	return route.Candidate{
		ID:                 item.ID,
		Provider:           item.Provider,
		Region:             item.Region,
		Ready:              ready,
		InFlight:           item.InFlight,
		MaxInFlight:        item.MaxInFlight,
		DownUntilOK:        !itemDown(item, now) && !itemModelDown(item, q, now),
		ScheduleClosed:     !itemScheduleOpen(item, now),
		HasModel:           itemHasModel(item, model),
		Priority:           routeItemWeight(item, q),
		ProviderFamily:     providerFamily,
		FEFOExpiry:         expiry,
		FEFORemaining:      remaining,
		FEFORemainingKnown: remainingKnown,
		FEFOResetAt:        resetAt,
	}
}
