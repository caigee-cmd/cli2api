package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// A member with AccountID is a deployment pinned to that account rather than
// the whole provider pool. Sibling accounts keep serving legacy members but
// cannot satisfy this member.
func TestAggregateMemberAccountPin(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	p.Upsert(Item{ID: "q2", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", AccountID: "q2", Priority: 0, Weight: 100},
		},
	})
	q1, _ := p.ByID("q1")
	q2, _ := p.ByID("q2")
	if _, ok := plan.matchMember(q1); ok {
		t.Fatal("q1 must not satisfy a member pinned to q2")
	}
	if member, ok := plan.matchMember(q2); !ok || member.AccountID != "q2" {
		t.Fatalf("q2 member = %+v ok=%v", member, ok)
	}
	for i := 0; i < 5; i++ {
		item, _ := reserveAggregateTest(t, p, plan, RouteQuery{PublicModel: plan.ID})
		if item.ID != "q2" {
			t.Fatalf("pinned member pick %d = %+v", i, item)
		}
	}
}

// An account with an empty catalog must not be admitted to an aggregate route
// by the generic unknown-catalog fail-open when its region does not match the
// plan member. The resolver is authoritative for virtual model IDs.
func TestAggregateExcludesUnknownCatalogOutsideMemberRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q-global", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	p.Upsert(Item{ID: "q-cn", Provider: "qoder", Region: "cn"}) // catalog not fetched
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationRoundRobin, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Region: "global", Model: "model-a", Priority: 0, Weight: 100},
		},
	})
	for i := 0; i < 10; i++ {
		item, _ := reserveAggregateTest(t, p, plan, RouteQuery{PublicModel: plan.ID})
		if item.ID != "q-global" {
			t.Fatalf("aggregate pick %d = %+v, want q-global", i, item)
		}
	}
}

// An account-specific deployment is more specific than a provider-wide
// wildcard member for the same model, even when the wildcard sorts first.
func TestAggregatePinnedMemberWinsOverWildcard(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", AccountID: "q1", Priority: 1, Weight: 400},
		},
	})
	q1, _ := p.ByID("q1")
	member, ok := plan.matchMember(q1)
	if !ok || member.AccountID != "q1" || member.Priority != 1 || member.Weight != 400 {
		t.Fatalf("pinned member = %+v ok=%v, want account-specific priority/weight", member, ok)
	}
}

func TestAggregatePriorityAlwaysPicksHighestPriority(t *testing.T) {
	p := aggTestPool()
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Model: "model-b", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	q := RouteQuery{PublicModel: plan.ID}
	for i := 0; i < 10; i++ {
		item, _ := reserveAggregateTest(t, p, plan, q)
		if item.ID != "workbuddy" {
			t.Fatalf("priority strategy pick %d = %+v, want workbuddy", i, item)
		}
	}
}

func TestAggregatePriorityFallsToNextOnCooldown(t *testing.T) {
	p := aggTestPool()
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Model: "model-b", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	// Cool the top-priority member's real model.
	top, _ := p.ByID("workbuddy")
	p.MarkClassified("workbuddy", Classified{Kind: KindRateLimit, Model: cooldownModel(top, "model-b"), Cooldown: time.Minute})
	item, _ := reserveAggregateTest(t, p, plan, RouteQuery{PublicModel: plan.ID})
	if item.ID != "qoder" {
		t.Fatalf("after top-priority cooldown want qoder, got %+v", item)
	}
}

func TestAggregateQuotaGateUsesResolvedAliasTarget(t *testing.T) {
	for _, layout := range []string{"flat", "nested"} {
		for _, strategy := range []accounts.AggregationStrategy{accounts.AggregationPriority, accounts.AggregationFEFOStrategy} {
			for _, gate := range []struct {
				name  string
				quota accounts.QuotaSnapshot
			}{
				{name: "exhausted", quota: accounts.QuotaSnapshot{Exceeded: true}},
				{name: "credit-floor", quota: accounts.QuotaSnapshot{Unit: "credits", Remaining: 1}},
			} {
				t.Run(layout+"/"+string(strategy)+"/"+gate.name, func(t *testing.T) {
					pool := NewPool(nil, nil)
					pool.SetDefaultCreditFloor(10)
					pool.Upsert(Item{
						ID: "account", Provider: "qoder", Models: []string{"free", "paid"},
						// Dispatch resolves aliases exactly once. "free" used as
						// a member name points at paid, not the free entry in the catalog.
						ModelAliases: map[string]string{"free-alias": "free", "free": "paid"},
						FreeModels:   []string{"free"}, Quota: &gate.quota,
					})
					for _, tc := range []struct {
						model     string
						available bool
					}{
						{model: "free-alias", available: true},
						{model: "free", available: false},
					} {
						t.Run(tc.model, func(t *testing.T) {
							members := []accounts.AggregationMember{{Provider: "qoder", Model: tc.model, AccountID: "account"}}
							plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: strategy, Members: members})
							if layout == "nested" {
								plan.Strategy = accounts.AggregationPriority
								plan.Seats = []accounts.RouteSeat{{ID: "group", Kind: "group", GroupID: "inner", GroupStrategy: strategy, GroupMembers: members}}
							}
							q := RouteQuery{PublicModel: plan.ID}
							if !pool.HasAggregateRoute(plan, q) {
								t.Fatalf("quota must not hide the %q capability", tc.model)
							}
							result := pool.selectAggregate(plan, q, true)
							if result.Available {
								pool.Release(result.Item.ID)
							}
							if result.Available != tc.available || result.QuotaBlocked != !tc.available {
								t.Fatalf("%q pick available=%t quotaBlocked=%t, want available=%t quotaBlocked=%t", tc.model, result.Available, result.QuotaBlocked, tc.available, !tc.available)
							}
							if result.Available && (result.Member.Model != tc.model || targetFor(result.Item, result.Member.Model).upstreamModel != "free") {
								t.Fatalf("reservation must keep the configured spelling and dispatch the real free model, got %+v", result)
							}
						})
					}
				})
			}
		}
	}
}

func TestAggregateFillFirstUsesMemberWeight(t *testing.T) {
	p := aggTestPool()
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationFillFirst, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			// Deliberately low account weight on workbuddy; member weight is high.
			{Provider: "workbuddy", Model: "model-b", Priority: 0, Weight: 500},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	p.items[1].Weight = 1   // workbuddy account weight tiny
	p.items[0].Weight = 200 // qoder account weight large
	for i := 0; i < 6; i++ {
		item, _ := reserveAggregateTest(t, p, plan, RouteQuery{PublicModel: plan.ID})
		if item.ID != "workbuddy" {
			t.Fatalf("fill-first should use member weight, pick %d = %+v", i, item)
		}
	}
}

func TestAggregateRoundRobinRotates(t *testing.T) {
	p := aggTestPool()
	p.SetRoutingStrategy(RoutingStrategyRoundRobin)
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationRoundRobin, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Model: "model-b", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	q := RouteQuery{PublicModel: plan.ID}
	seen := map[string]bool{}
	for i := 0; i < 6; i++ {
		item, _ := reserveAggregateTest(t, p, plan, q)
		seen[item.ID] = true
	}
	if !seen["workbuddy"] || !seen["qoder"] {
		t.Fatalf("round-robin should rotate across members, seen=%v", seen)
	}
}

// A cross-provider aggregate route must not inherit the pool's region latch:
// its members are already provider/region-qualified, and latching one region
// would route every request to that region's provider only.
func TestAggregateRoundRobinDoesNotLatchRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"shared"}})
	p.Upsert(Item{ID: "q2", Provider: "qoder", Region: "global", Models: []string{"shared"}})
	p.Upsert(Item{ID: "w1", Provider: "workbuddy", Region: "cn", Models: []string{"shared"}})
	p.Upsert(Item{ID: "w2", Provider: "workbuddy", Region: "cn", Models: []string{"shared"}})

	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationRoundRobin, MaxAttempts: 4,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "shared", Priority: 0, Weight: 100},
			{Provider: "workbuddy", Model: "shared", Priority: 0, Weight: 100},
		},
	})
	q := RouteQuery{PublicModel: plan.ID}
	counts := map[string]int{}
	for i := 0; i < 20; i++ {
		item, _ := reserveAggregateTest(t, p, plan, q)
		counts[item.Provider]++
	}
	if counts["qoder"] == 0 || counts["workbuddy"] == 0 {
		t.Fatalf("aggregate route latched one provider: %v", counts)
	}
}

// TestAggregateFailoverCrossesMemberRegions guards the cross-provider
// invariant: aggregated members carry their own provider/region, so the route
// loop must NOT pin the first member's region. A cn member falling through must
// be able to reach a global member, and plan.MaxAttempts must survive the first
// pick instead of being recomputed from the pinned region.
func TestAggregateFailoverCrossesMemberRegions(t *testing.T) {
	p := NewPool(
		[]string{"http://qoder-cn:3020", "http://wb-global:3020"},
		[]string{"qoder", "workbuddy"},
	)
	p.items[0].Provider = "qoder"
	p.items[0].Region = "cn"
	p.items[1].Provider = "workbuddy"
	p.items[1].Region = "global"
	p.MergeModels("qoder", []string{"shared"})
	p.MergeModels("workbuddy", []string{"shared"})

	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority,
		AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Region: "cn", Model: "shared", Priority: 0, Weight: 100},
			{Provider: "workbuddy", Region: "", Model: "shared", Priority: 1, Weight: 100},
		},
	})
	e := ChatExecutor{Pool: p}
	loop := e.newRouteLoop(RouteInput{AggregatePlan: plan, PublicModel: "my-model"}, "my-model", nil)

	first, _, err := loop.pickNextReserved(e)
	if err != nil {
		t.Fatalf("first pick: %v", err)
	}
	if got := NormalizeRegion(first.item.Region); got != "cn" {
		t.Fatalf("first pick region=%q, want cn", got)
	}
	e.releaseInFlight("", first.item.ID)
	if loop.working.RegionFilter != "" {
		t.Fatalf("aggregated loop must not pin a region, got %q", loop.working.RegionFilter)
	}
	if loop.attempts != 3 {
		t.Fatalf("attempts after first pick=%d, want 3 (plan.MaxAttempts is a total budget)", loop.attempts)
	}

	// A second attempt must be allowed to cross the member region. Excluding the
	// cn member leaves the global workbuddy member as the next candidate.
	if !loop.failover(e, first, first.item.ID, Classified{Failover: true}, nil) {
		t.Fatal("expected remaining attempt budget")
	}
	second, _, err := loop.pickNextReserved(e)
	if err != nil {
		t.Fatalf("failover should reach the global member: %v", err)
	}
	e.releaseInFlight("", second.item.ID)
	if got := NormalizeRegion(second.item.Region); got != "global" {
		t.Fatalf("failover region=%q, want global", got)
	}
	if loop.attempts != 3 {
		t.Fatalf("attempts after failover=%d, want 3 (plan.MaxAttempts must not be overwritten)", loop.attempts)
	}
}
