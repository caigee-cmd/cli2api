package executor

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// Every strategy the pool can resolve must pick through core/route.SelectStateful:
// pickRouteLocked has no second selection path, so an unmapped strategy would
// silently fall back to core round-robin and lose its selection semantics. This
// test fails first when a new strategy is added without a core/route mapping.
func TestEveryLiveStrategyUsesCoreRoute(t *testing.T) {
	inputs := []string{
		"",
		"unknown-strategy",
		AggregationStrategyPriority,
		RoutingStrategyFillFirst,
		RoutingStrategyPrimary,
		RoutingStrategyWeightedRoundRobin,
		RoutingStrategyBalanced,
		RoutingStrategyRoundRobin,
		RoutingStrategyFEFO,
		RoutingStrategyLeastBusy,
		RoutingStrategyAdaptive,
	}
	inputs = append(inputs, accounts.CanonicalRoutingStrategies()...)

	for _, raw := range inputs {
		p := NewPool(nil, nil)
		p.SetRoutingStrategy(raw)
		if got := p.effectiveRoutingStrategy(RouteQuery{}); !mappedToCoreRoute(got) {
			t.Fatalf("pool strategy %q resolves to %q, which is not mapped onto core/route", raw, got)
		}
		// A per-query override resolves through the same normalization.
		p.SetRoutingStrategy(RoutingStrategyLeastBusy)
		if got := p.effectiveRoutingStrategy(RouteQuery{StrategyOverride: raw}); !mappedToCoreRoute(got) {
			t.Fatalf("strategy override %q resolves to %q, which is not mapped onto core/route", raw, got)
		}
	}
}

func mappedToCoreRoute(strategy string) bool {
	_, ok := coreRouteStrategy(strategy)
	return ok
}
