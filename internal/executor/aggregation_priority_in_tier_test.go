package executor

import (
	"reflect"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// priorityInTierPool models a canvas group whose first seat is one wildcard
// WorkBuddy member matching several accounts, followed by Trae and CodeArts
// seats. The wildcard member weight is a constant across siblings, so in-tier
// selection must use each account's own weight (console "priority") and live
// health rather than the member weight or ID order.
func priorityInTierPool() *Pool {
	p := NewPool(nil, nil)
	ready := boolPtr(true)
	p.Upsert(Item{ID: "aaa", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 10, Models: []string{"m"}})
	p.Upsert(Item{ID: "zzz", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 90, Models: []string{"m"}})
	p.Upsert(Item{ID: "tr1", Provider: "trae", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	p.Upsert(Item{ID: "ca1", Provider: "codearts", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	return p
}

func priorityInTierPlan() *AggregatePlan {
	return NewAggregatePlan(accounts.Aggregation{
		ID:             "m",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		MaxAttempts:    0,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 0, Weight: 50},
			{Provider: "trae", Region: "cn", Model: "m", Priority: 1, Weight: 50},
			{Provider: "codearts", Region: "cn", Model: "m", Priority: 2, Weight: 50},
		},
	})
}

func TestTopPriorityTierCandIsContiguousPrefix(t *testing.T) {
	items := []Item{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}
	prio := map[string]int{"a": 0, "b": 0, "c": 0, "d": 1, "e": 2}
	resolver := func(it Item) int { return prio[it.ID] }
	cand := []int{0, 1, 2, 3, 4}

	if got := topPriorityTierCand(items, cand, resolver); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Fatalf("top tier = %v, want [0 1 2]", got)
	}
	if got := topPriorityTierCand(items, cand, func(Item) int { return 0 }); len(got) != len(cand) {
		t.Fatalf("uniform tier = %v, want all %d candidates", got, len(cand))
	}
	if got := topPriorityTierCand(items, nil, resolver); got != nil {
		t.Fatalf("empty cand = %v, want nil", got)
	}
	if got := topPriorityTierCand(items, cand, nil); !reflect.DeepEqual(got, cand) {
		t.Fatalf("nil resolver = %v, want original cand", got)
	}
}

// The defining invariant of ordered routing: while the highest-priority ready
// tier has any account, selection must never land on a lower tier, regardless
// of the in-tier weighted-random choice.
func TestAggregatePriorityNeverLeavesTopTier(t *testing.T) {
	p := priorityInTierPool()
	q := aggRouteQuery(priorityInTierPlan())
	for i := 0; i < 100; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatalf("pick %d: no route", i)
		}
		if item.ID != "aaa" && item.ID != "zzz" {
			t.Fatalf("pick %d = %q, must stay in top workbuddy tier {aaa,zzz}", i, item.ID)
		}
	}
}

// With no health samples, the two top-tier siblings differ only in account
// weight (10 vs 90) while sharing one wildcard member weight (50). The high
// account weight must dominate; an implementation that kept the member
// resolver would score both siblings identically and fall back to ID order.
func TestAggregatePriorityInTierUsesAccountWeight(t *testing.T) {
	p := priorityInTierPool()
	q := aggRouteQuery(priorityInTierPlan())
	counts := map[string]int{}
	for i := 0; i < 300; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatalf("pick %d: no route", i)
		}
		counts[item.ID]++
	}
	if counts["zzz"] <= counts["aaa"]*2 {
		t.Fatalf("high account weight must dominate in-tier picks, counts=%v", counts)
	}
}

// Equal account weights: live health (error EMA) must demote the flaky
// sibling inside the top tier, mirroring the global adaptive strategy.
func TestAggregatePriorityInTierPrefersHealthy(t *testing.T) {
	p := NewPool(nil, nil)
	ready := boolPtr(true)
	p.Upsert(Item{ID: "flaky", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	p.Upsert(Item{ID: "healthy", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	p.Upsert(Item{ID: "tr1", Provider: "trae", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "m", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 0},
			{Provider: "trae", Region: "cn", Model: "m", Priority: 1},
		},
	})
	p.mu.Lock()
	p.ensureAdaptiveLocked()
	p.adaptive[adaptiveKey("flaky", "m")] = &adaptiveSample{errorEMA: 0.95, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("healthy", "m")] = &adaptiveSample{errorEMA: 0.02, samples: 20, updatedAt: time.Now()}
	p.mu.Unlock()

	q := aggRouteQuery(plan)
	counts := map[string]int{}
	for i := 0; i < 200; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatalf("pick %d: no route", i)
		}
		counts[item.ID]++
	}
	if counts["healthy"] <= counts["flaky"]*2 {
		t.Fatalf("in-tier adaptive must prefer the healthy account, counts=%v", counts)
	}
}

// A same-tier session pin is honored before in-tier scoring, so a multi-turn
// conversation keeps its cache affinity even when the pinned account has the
// lower weight. A pin on a lower tier is covered by the sticky-escape tests.
func TestAggregatePrioritySameTierPinBeatsInTierWeight(t *testing.T) {
	p := priorityInTierPool()
	q := aggRouteQuery(priorityInTierPlan())
	q.PreferAccount = "aaa" // weight 10 vs sibling zzz weight 90
	for i := 0; i < 5; i++ {
		item, ok := p.PickRoute(q)
		if !ok || item.ID != "aaa" {
			t.Fatalf("pick %d = %+v ok=%v, want same-tier pinned aaa", i, item, ok)
		}
	}
}

// Once every account in the top tier is excluded (failed / cooled down), the
// next pick must fall through to the next canvas tier rather than reuse a
// dead sibling.
func TestAggregatePriorityFallsToNextTierWhenTopExcluded(t *testing.T) {
	p := priorityInTierPool()
	q := aggRouteQuery(priorityInTierPlan())
	q.Excluded = map[string]struct{}{"aaa": {}, "zzz": {}}

	item, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("expected the trae tier to serve after the workbuddy tier was excluded")
	}
	if item.ID != "tr1" {
		t.Fatalf("got %q, want tr1 after the whole top tier was excluded", item.ID)
	}
}

// The canvas (Seats) stack is what a pipeline document actually resolves to:
// one wildcard member seat expands to several accounts, and planForSeat runs
// that child through the priority Pool path. In-tier account weight must still
// drive the choice and the request must stay inside the first seat.
func TestPickSeatsWildcardSeatUsesInTierAccountWeight(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	ready := boolPtr(true)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 10, Models: []string{"m"}})
	pool.Upsert(Item{ID: "wb2", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 90, Models: []string{"m"}})
	pool.Upsert(Item{ID: "tr1", Provider: "trae", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})

	wbMember := accounts.AggregationMember{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 0, Weight: 50}
	trMember := accounts.AggregationMember{Provider: "trae", Region: "cn", Model: "m", Priority: 1, Weight: 50}
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 0,
		Members: []accounts.AggregationMember{wbMember, trMember},
	})
	plan.Seats = []accounts.RouteSeat{
		{ID: "b1", Kind: "member", Priority: 0, Weight: 50, Member: wbMember},
		{ID: "b2", Kind: "member", Priority: 1, Weight: 50, Member: trMember},
	}
	exec := ChatExecutor{Pool: pool}

	counts := map[string]int{}
	for i := 0; i < 200; i++ {
		item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, plan)
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		if item.ID != "wb1" && item.ID != "wb2" {
			t.Fatalf("pick %d = %q, must stay inside the wildcard B1 seat", i, item.ID)
		}
		counts[item.ID]++
	}
	if counts["wb2"] <= counts["wb1"]*2 {
		t.Fatalf("wildcard seat must use account weight, counts=%v", counts)
	}
}

// Ordered failover across the canvas stack: a failed sibling is excluded and
// the next pick stays in the same seat on its remaining account; only after
// the whole seat is exhausted does the walk reach the next seat.
func TestPickSeatsWalksSiblingsBeforeNextSeat(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	ready := boolPtr(true)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	pool.Upsert(Item{ID: "wb2", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})
	pool.Upsert(Item{ID: "tr1", Provider: "trae", Region: "cn", Ready: ready, Weight: 50, Models: []string{"m"}})

	wbMember := accounts.AggregationMember{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 0, Weight: 50}
	trMember := accounts.AggregationMember{Provider: "trae", Region: "cn", Model: "m", Priority: 1, Weight: 50}
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 0,
		Members: []accounts.AggregationMember{wbMember, trMember},
	})
	plan.Seats = []accounts.RouteSeat{
		{ID: "b1", Kind: "member", Priority: 0, Weight: 50, Member: wbMember},
		{ID: "b2", Kind: "member", Priority: 1, Weight: 50, Member: trMember},
	}
	exec := ChatExecutor{Pool: pool}

	item, err := exec.pick("req", "wb1", "", "", "outer", nil, map[string]struct{}{}, nil, plan)
	if err != nil || item.ID != "wb1" {
		t.Fatalf("first pinned pick = %+v err=%v, want wb1", item, err)
	}
	item, err = exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{"wb1": {}}, nil, plan)
	if err != nil || item.ID != "wb2" {
		t.Fatalf("after wb1 excluded = %+v err=%v, want same-seat wb2", item, err)
	}
	item, err = exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{"wb1": {}, "wb2": {}}, nil, plan)
	if err != nil || item.ID != "tr1" {
		t.Fatalf("after whole B1 seat excluded = %+v err=%v, want next-seat tr1", item, err)
	}
}

// Weight is scoped to the provider seat inside an ordered aggregation. A
// high-weight account on a later provider seat must not outrank a low-weight
// account on the earlier provider: canvas tier order wins across providers,
// and account weight only competes within the same tier/seat.
func TestAggregatePriorityWeightDoesNotCrossProviderTier(t *testing.T) {
	p := NewPool(nil, nil)
	ready := boolPtr(true)
	p.Upsert(Item{ID: "wb-low", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 1, Models: []string{"m"}})
	p.Upsert(Item{ID: "tr-high", Provider: "trae", Region: "cn", Ready: ready, Weight: 100, Models: []string{"m"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "m", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 0},
			{Provider: "trae", Region: "cn", Model: "m", Priority: 1},
		},
	})
	q := aggRouteQuery(plan)
	for i := 0; i < 50; i++ {
		item, ok := p.PickRoute(q)
		if !ok || item.ID != "wb-low" {
			t.Fatalf("pick %d = %+v ok=%v, want earlier-provider wb-low despite its low weight", i, item, ok)
		}
	}
}

// In a plain (non-aggregated) route there is no provider tier: accounts from
// different providers share one pool and account weight competes globally.
// This is the contrast to the scoped behavior above.
func TestPlainPoolWeightAppliesAcrossProviders(t *testing.T) {
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	ready := boolPtr(true)
	p.Upsert(Item{ID: "wb-low", Provider: "workbuddy", Region: "cn", Ready: ready, Weight: 1, Models: []string{"m"}})
	p.Upsert(Item{ID: "tr-high", Provider: "trae", Region: "cn", Ready: ready, Weight: 100, Models: []string{"m"}})

	// No plan / no PriorityResolver: plain global pool with an empty provider
	// filter, exactly what the cross-provider pool switch produces for a bare
	// model request.
	q := RouteQuery{PublicModel: "m"}
	counts := map[string]int{}
	for i := 0; i < 300; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatalf("pick %d: no route", i)
		}
		counts[item.ID]++
	}
	if counts["tr-high"] <= counts["wb-low"]*2 {
		t.Fatalf("plain pool must compare weight across providers, counts=%v", counts)
	}
}
