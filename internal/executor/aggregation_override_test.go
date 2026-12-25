package executor

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestAggregateUsesGlobalStrategyWhenOverrideOff(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetRoutingStrategy(RoutingStrategyLeastBusy)
	pool.SetAggregationStrategyOverride(false)
	pool.Upsert(Item{ID: "busy", Provider: "qoder", Models: []string{"m"}, InFlight: 3, MaxInFlight: 8})
	pool.Upsert(Item{ID: "idle", Provider: "qoder", Models: []string{"m"}, InFlight: 0, MaxInFlight: 8})

	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "logical", Strategy: accounts.AggregationPriority,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "m", AccountID: "busy", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "m", AccountID: "idle", Priority: 1, Weight: 100},
		},
	})
	ex := NewChatExecutor(pool, "")
	q := ex.routeQuery("", "", "", "logical", nil, nil, nil, plan)
	if q.StrategyOverride != "" {
		t.Fatalf("override off must not set StrategyOverride, got %q", q.StrategyOverride)
	}
	if q.PriorityResolver != nil {
		t.Fatal("override off must not install a priority resolver")
	}
	picked, ok := pool.PickRoute(q)
	if !ok || picked.ID != "idle" {
		t.Fatalf("global least-busy must win over stored priority, picked=%+v ok=%v", picked, ok)
	}
}

func TestAggregateUsesModelStrategyWhenOverrideOn(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetRoutingStrategy(RoutingStrategyLeastBusy)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "busy", Provider: "qoder", Models: []string{"m"}, InFlight: 3, MaxInFlight: 8})
	pool.Upsert(Item{ID: "idle", Provider: "qoder", Models: []string{"m"}, InFlight: 0, MaxInFlight: 8})

	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "logical", Strategy: accounts.AggregationPriority,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "m", AccountID: "busy", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "m", AccountID: "idle", Priority: 1, Weight: 100},
		},
	})
	ex := NewChatExecutor(pool, "")
	q := ex.routeQuery("", "", "", "logical", nil, nil, nil, plan)
	if q.StrategyOverride != string(accounts.AggregationPriority) {
		t.Fatalf("override on must set StrategyOverride to priority, got %q", q.StrategyOverride)
	}
	if q.PriorityResolver == nil {
		t.Fatal("priority override must install a priority resolver")
	}
	picked, ok := pool.PickRoute(q)
	if !ok || picked.ID != "busy" {
		t.Fatalf("priority override must prefer busy (priority 0), picked=%+v ok=%v", picked, ok)
	}
}
