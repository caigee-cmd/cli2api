package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// priorityStickyPool mirrors the canvas in the reported incident: four seat
// cards — WorkBuddy CN (all accounts), Trae Solo CN, CodeArts CN, and a final
// custom-API seat with two explicitly checked accounts. Every account is ready
// and serves the same virtual model.
func priorityStickyPool() *Pool {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Models: []string{"deepseek-v4.1-flash"}})
	p.Upsert(Item{ID: "wb2", Provider: "workbuddy", Region: "cn", Models: []string{"deepseek-v4.1-flash"}})
	p.Upsert(Item{ID: "tr1", Provider: "trae", Region: "cn", Models: []string{"deepseek-v4.1-flash"}})
	p.Upsert(Item{ID: "ca1", Provider: "codearts", Region: "cn", Models: []string{"deepseek-v4.1-flash"}})
	p.Upsert(Item{ID: "cu1", Provider: "custom", Region: "global", Models: []string{"deepseek-v4.1-flash"}})
	p.Upsert(Item{ID: "cu2", Provider: "custom", Region: "global", Models: []string{"deepseek-v4.1-flash"}})
	return p
}

func priorityStickyPlan(strategy accounts.AggregationStrategy) *AggregatePlan {
	return NewAggregatePlan(accounts.Aggregation{
		ID:             "deepseek-v4.1-flash",
		Strategy:       strategy,
		AllowFallbacks: true,
		MaxAttempts:    0,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 0},
			{Provider: "trae", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 1},
			{Provider: "codearts", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 2},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash", AccountID: "cu1", Priority: 3},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash", AccountID: "cu2", Priority: 4},
		},
	})
}

// A session pinned to the last seat (custom API) must not bypass canvas
// priority while an earlier seat still has a ready account. This is the core
// "ordered strategy must not escape" regression.
func TestAggregatePriorityIgnoresCrossTierStickyPin(t *testing.T) {
	p := priorityStickyPool()
	plan := priorityStickyPlan(accounts.AggregationPriority)
	q := aggRouteQuery(plan)
	q.PreferAccount = "cu1" // session was bound to the final custom-API seat

	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatalf("pick %d: expected a route", i)
		}
		if item.ID != "wb1" && item.ID != "wb2" {
			t.Fatalf("pick %d = %q, want a B1 workbuddy account; cross-tier sticky cu1 must not escape", i, item.ID)
		}
	}
}

// The same guarantee holds when the pin is on the second custom account: the
// earlier custom account (priority 3) still outranks it (priority 4).
func TestAggregatePriorityIgnoresLowerPriorityPinWithinSeat(t *testing.T) {
	p := priorityStickyPool()
	plan := priorityStickyPlan(accounts.AggregationPriority)
	q := aggRouteQuery(plan)
	q.PreferAccount = "cu2"

	item, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("expected a route")
	}
	if item.ID != "wb1" && item.ID != "wb2" {
		t.Fatalf("got %q, want an earlier B1 account while it is ready", item.ID)
	}
}

// A pin inside the highest-priority ready tier is honored so multi-turn
// conversations keep provider-side session/prefix cache affinity.
func TestAggregatePriorityKeepsSameTierStickyPin(t *testing.T) {
	p := priorityStickyPool()
	plan := priorityStickyPlan(accounts.AggregationPriority)
	q := aggRouteQuery(plan)
	q.PreferAccount = "wb2" // same priority tier (0) as the first candidate wb1

	for i := 0; i < 5; i++ {
		item, ok := p.PickRoute(q)
		if !ok || item.ID != "wb2" {
			t.Fatalf("pick %d = %+v ok=%v, want same-tier pinned wb2", i, item, ok)
		}
	}
}

// When every earlier seat is unavailable, the pin on the last seat is allowed
// to serve as the normal priority-ordered fallback (no earlier candidate exists).
func TestAggregatePriorityStickyPinFallsThroughWhenEarlierSeatsDown(t *testing.T) {
	p := priorityStickyPool()
	for _, id := range []string{"wb1", "wb2", "tr1", "ca1"} {
		p.MarkDown(id, time.Hour, "cooling")
	}
	plan := priorityStickyPlan(accounts.AggregationPriority)
	q := aggRouteQuery(plan)
	q.PreferAccount = "cu1"

	item, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("expected the last-seat account to serve as fallback")
	}
	if item.ID != "cu1" {
		t.Fatalf("got %q, want cu1 when only the custom seat is ready", item.ID)
	}
}

// Round-robin / weighted strategies keep the historical hot-pin short-circuit:
// session affinity must still bypass rotation there. The priority-only
// restriction must not leak into other strategies.
func TestAggregateRoundRobinStillHonorsStickyPin(t *testing.T) {
	p := priorityStickyPool()
	plan := priorityStickyPlan(accounts.AggregationRoundRobin)
	q := aggRouteQuery(plan)
	q.PreferAccount = "cu1"

	item, ok := p.PickRoute(q)
	if !ok || item.ID != "cu1" {
		t.Fatalf("round-robin hot pin = %+v ok=%v, want cu1", item, ok)
	}
}

// Without a PriorityResolver (plain provider route), PreferAccount keeps its
// historical short-circuit even if the query carries a priority strategy
// string. This guards the resolver-gated condition.
func TestPriorityStrategyWithoutResolverKeepsHotPin(t *testing.T) {
	p := priorityStickyPool()
	q := RouteQuery{
		PublicModel:      "deepseek-v4.1-flash",
		PreferAccount:     "cu1",
		StrategyOverride: string(accounts.AggregationPriority),
	}
	item, ok := p.PickRoute(q)
	if !ok || item.ID != "cu1" {
		t.Fatalf("resolver-less priority query = %+v ok=%v, want hot-pinned cu1", item, ok)
	}
}
