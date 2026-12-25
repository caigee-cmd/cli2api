package executor

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestPriorityTierCountCountsNestedGroupLeaves(t *testing.T) {
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationPriority})
	plan.Members = []accounts.AggregationMember{
		{Provider: "qoder", Model: "a", Priority: 0},
		{Provider: "qoder", Model: "b", Priority: 1},
		{Provider: "qoder", Model: "c", Priority: 2},
	}
	plan.Seats = []accounts.RouteSeat{{
		ID: "group", Kind: "group", GroupStrategy: accounts.AggregationRoundRobin,
		GroupMembers: plan.Members,
	}}
	if got := plan.PriorityTierCount(); got != 3 {
		t.Fatalf("tier count = %d, want 3 leaf priorities", got)
	}
}

func TestRoundRobinKeepsDuplicateSeatIDs(t *testing.T) {
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationRoundRobin})
	plan.Members = []accounts.AggregationMember{
		{Provider: "qoder", Model: "a", Priority: 0},
		{Provider: "qoder", Model: "b", Priority: 1},
	}
	plan.Seats = []accounts.RouteSeat{
		{ID: "same", Kind: "member", Member: plan.Members[0]},
		{ID: "same", Kind: "member", Member: plan.Members[1]},
	}
	order := (ChatExecutor{}).orderedSeats(plan, "outer", nil, nil, nil, true)
	if len(order) != 2 || order[0].Member.Model != "a" || order[1].Member.Model != "b" {
		t.Fatalf("duplicate seat IDs collapsed the rotation: %+v", order)
	}
}

func TestSeatOrderDoesNotFlattenToModelName(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "a", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	pool.Upsert(Item{ID: "z", Provider: "qoder", Region: "global", Models: []string{"model-z"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-z", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	plan.Seats = []accounts.RouteSeat{
		{ID: "first", Kind: "member", Priority: 0, Weight: 100, Member: plan.Members[0]},
		{ID: "second", Kind: "member", Priority: 1, Weight: 100, Member: plan.Members[1]},
	}
	exec := ChatExecutor{Pool: pool}
	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, plan)
	if err != nil || item.ID != "z" {
		t.Fatalf("first pick = %+v %v", item, err)
	}
	item, err = exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{"z": {}}, nil, plan)
	if err != nil || item.ID != "a" {
		t.Fatalf("second pick = %+v %v", item, err)
	}
}

func TestPickSeatsFailoverDisabledLocksFirstSeat(t *testing.T) {
	// The pool only serves the second seat's provider. The first (canvas-left)
	// seat has no ready account, so the route must either stay on it (failover
	// off) or walk to the ready later seat (failover on).
	newPool := func() *Pool {
		pool := NewPool(nil, nil)
		pool.SetAggregationStrategyOverride(true)
		pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
		return pool
	}
	newPlan := func(allowFallbacks bool) *AggregatePlan {
		plan := NewAggregatePlan(accounts.Aggregation{
			ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: allowFallbacks,
			Members: []accounts.AggregationMember{
				{Provider: "workbuddy", Model: "model-a", Priority: 0, Weight: 100},
				{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
			},
		})
		plan.Seats = []accounts.RouteSeat{
			{ID: "b1", Kind: "member", Priority: 0, Weight: 100, Member: plan.Members[0]},
			{ID: "b4", Kind: "member", Priority: 1, Weight: 100, Member: plan.Members[1]},
		}
		return plan
	}

	// Failover disabled: stay on the first seat and fail rather than escape to
	// the ready qoder seat.
	exec := ChatExecutor{Pool: newPool()}
	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, newPlan(false))
	if err == nil {
		t.Fatalf("failover off must fail when the primary seat has no account, got item %+v", item)
	}
	if item.ID != "" {
		t.Fatalf("failover off must not escape to a later seat, got item %q", item.ID)
	}

	// Failover enabled (ordered fallback): walk to the ready later seat.
	exec = ChatExecutor{Pool: newPool()}
	item, err = exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, newPlan(true))
	if err != nil {
		t.Fatalf("failover on should reach the ready later seat: %v", err)
	}
	if item.ID != "q1" {
		t.Fatalf("failover on should pick the ready qoder seat, got %q", item.ID)
	}
}

func TestPickSeatsFailoverDisabledUsesReadyFirstSeat(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Models: []string{"model-b"}})
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: false,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "model-b", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	plan.Seats = []accounts.RouteSeat{
		{ID: "b1", Kind: "member", Priority: 0, Weight: 100, Member: plan.Members[0]},
		{ID: "b4", Kind: "member", Priority: 1, Weight: 100, Member: plan.Members[1]},
	}
	exec := ChatExecutor{Pool: pool}
	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, plan)
	if err != nil {
		t.Fatalf("ready primary seat should be picked: %v", err)
	}
	if item.ID != "wb1" {
		t.Fatalf("failover off must lock the first ready seat, got %q", item.ID)
	}
}
