package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

// TestCoreRoutePreferMatchesPoolPreferAccount guards the W10 cutover seam:
// for a simple ready pool, core/route.Select Prefer pin must agree with
// Pool.PickRoute PreferAccount. Broader strategies stay executor-owned.
func TestCoreRoutePreferMatchesPoolPreferAccount(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Region: "global", Models: []string{"glm-5.3"}, Weight: 99})
	p.Upsert(Item{ID: "pin", Provider: "qoder", Region: "global", Models: []string{"glm-5.3"}, Weight: 1})

	q := RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "qoder", PreferAccount: "pin"}
	got, ok := p.PickRoute(q)
	if !ok || got.ID != "pin" {
		t.Fatalf("pool prefer got=%+v ok=%v", got, ok)
	}

	cands := []route.Candidate{
		{ID: "a", Provider: "qoder", Region: "global", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99},
		{ID: "pin", Provider: "qoder", Region: "global", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	core, err := route.Select(route.Query{Provider: "qoder", Model: "glm-5.3", Prefer: "pin"}, cands)
	if err != nil || core.ID != got.ID {
		t.Fatalf("core/route prefer=%+v err=%v pool=%q", core, err, got.ID)
	}
}

func TestPickRouteV2LiveUsesCoreFillFirst(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyFillFirst)
	p.Upsert(Item{ID: "low", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 10})
	p.Upsert(Item{ID: "high-a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50})
	p.Upsert(Item{ID: "high-b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50})
	got, ok := p.PickRoute(RouteQuery{PublicModel: "m", ProviderFilter: "qoder"})
	if !ok || got.ID != "high-a" {
		t.Fatalf("v2 fill-first got=%+v ok=%v", got, ok)
	}
}

func TestPickRoutePreferUnderShadowStillPins(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "shadow")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Region: "global", Models: []string{"glm-5.3"}, Weight: 99})
	p.Upsert(Item{ID: "pin", Provider: "qoder", Region: "global", Models: []string{"glm-5.3"}, Weight: 1})
	got, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "qoder", PreferAccount: "pin"})
	if !ok || got.ID != "pin" {
		t.Fatalf("shadow prefer got=%+v ok=%v", got, ok)
	}
}

func TestCoreRouteFillFirstMatchesPool(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyFillFirst)
	p.Upsert(Item{ID: "low", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 10})
	p.Upsert(Item{ID: "high-b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50})
	p.Upsert(Item{ID: "high-a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50})
	got, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || got.ID != "high-a" {
		t.Fatalf("pool fill-first got=%+v ok=%v", got, ok)
	}
	now := time.Now()
	q := RouteQuery{PublicModel: "m"}
	cands := []route.Candidate{
		candidateFromItem(Item{ID: "low", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 10}, q, now),
		candidateFromItem(Item{ID: "high-b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50}, q, now),
		candidateFromItem(Item{ID: "high-a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50}, q, now),
	}
	core, err := route.Select(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyFillFirst}, cands)
	if err != nil || core.ID != got.ID {
		t.Fatalf("core/route fill-first=%+v err=%v pool=%q", core, err, got.ID)
	}
}

func TestCoreRouteFEFOMatchesPool(t *testing.T) {
	later := fefoItem("later", fefoPack(20, fefoTime(3, 12)))
	earlier := fefoItem("earlier", fefoPack(10, fefoTime(1, 12)))
	p := fefoPool(later, earlier)
	q := RouteQuery{PublicModel: "paid"}
	got, ok := p.PickRoute(q)
	if !ok || got.ID != "earlier" {
		t.Fatalf("pool FEFO got=%+v ok=%v", got, ok)
	}
	now := time.Now()
	cands := []route.Candidate{
		candidateFromItem(later, q, now),
		candidateFromItem(earlier, q, now),
	}
	core, err := route.SelectStateful(route.Query{Model: "paid", Strategy: route.StrategyFEFO}, cands, &route.State{})
	if err != nil || core.ID != got.ID {
		t.Fatalf("core/route FEFO=%+v err=%v pool=%q", core, err, got.ID)
	}
}

func TestCoreRouteAdaptiveSameRollMatches(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1})
	p.Upsert(Item{ID: "b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50})
	q := RouteQuery{PublicModel: "m", ProviderFilter: "qoder"}
	got, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("adaptive pick failed")
	}
	roll := p.lastAdaptiveRoll
	now := time.Now()
	cands := []route.Candidate{
		p.projectCoreCandidate(Item{ID: "a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, q, now, route.StrategyAdaptive),
		p.projectCoreCandidate(Item{ID: "b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50}, q, now, route.StrategyAdaptive),
	}
	core, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyAdaptive}, cands, &route.State{AdaptiveRoll: roll})
	if err != nil || core.ID != got.ID {
		t.Fatalf("core adaptive=%+v err=%v pool=%q roll=%v", core, err, got.ID, roll)
	}
}

func TestCoreRouteAdaptiveMatchesFixedRoll(t *testing.T) {
	ready := true
	items := []route.Candidate{
		candidateFromItem(Item{ID: "a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, RouteQuery{PublicModel: "m"}, time.Now()),
		candidateFromItem(Item{ID: "b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 50}, RouteQuery{PublicModel: "m"}, time.Now()),
	}
	st := &route.State{AdaptiveRoll: 0.01}
	core, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyAdaptive}, items, st)
	if err != nil {
		t.Fatal(err)
	}
	// Replay the same roll through AdaptivePickWeighted directly.
	direct := route.AdaptivePickWeighted(items, "", 0.01)
	if core.ID != direct.ID {
		t.Fatalf("SelectStateful=%q AdaptivePickWeighted=%q", core.ID, direct.ID)
	}
}

func TestCoreRouteAggPriorityKeepsTopTier(t *testing.T) {
	items := []route.Candidate{
		{ID: "late", Provider: "custom", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99, AggPriority: 2},
		{ID: "early-b", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, AggPriority: 1},
		{ID: "early-a", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 10, AggPriority: 1},
	}
	st := &route.State{AdaptiveRoll: 0}
	got, err := route.SelectStateful(route.Query{Model: "m", Strategy: route.StrategyAggPriority, Prefer: "late"}, items, st)
	if err != nil || got.AggPriority != 1 {
		t.Fatalf("must stay in top tier, got=%+v err=%v", got, err)
	}
}

func TestCoreRouteWRRMatchesPool(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyWeightedRoundRobin)
	p.Upsert(Item{ID: "heavy", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 3})
	p.Upsert(Item{ID: "light", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1})

	q := RouteQuery{PublicModel: "m", ProviderFilter: "qoder"}
	got, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("pool WRR pick failed")
	}

	st := &route.State{Counters: map[string]int64{}}
	now := time.Now()
	cands := []route.Candidate{
		candidateFromItem(Item{ID: "heavy", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 3}, q, now),
		candidateFromItem(Item{ID: "light", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, q, now),
	}
	core, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyWRR}, cands, st)
	if err != nil || core.ID != got.ID {
		t.Fatalf("core/route WRR first pick=%+v err=%v pool=%q", core, err, got.ID)
	}
}

func TestCoreRouteRoundRobinMatchesPool(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyRoundRobin)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1})
	p.Upsert(Item{ID: "b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1})
	p.Upsert(Item{ID: "c", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1})

	q := RouteQuery{PublicModel: "m", ProviderFilter: "qoder"}
	first, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("first pick")
	}
	second, ok := p.PickRoute(q)
	if !ok {
		t.Fatal("second pick")
	}
	if first.ID == second.ID {
		t.Fatalf("round-robin did not advance: %q then %q", first.ID, second.ID)
	}

	st := &route.State{LastID: first.ID}
	now := time.Now()
	cands := []route.Candidate{
		candidateFromItem(Item{ID: "a", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, q, now),
		candidateFromItem(Item{ID: "b", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, q, now),
		candidateFromItem(Item{ID: "c", Provider: "qoder", Ready: &ready, Models: []string{"m"}, Weight: 1}, q, now),
	}
	core, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyRoundRobin}, cands, st)
	if err != nil || core.ID != second.ID {
		t.Fatalf("core/route RR=%+v err=%v pool second=%q", core, err, second.ID)
	}
}

func TestCoreRouteLeastBusyMatchesPool(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyLeastBusy)
	p.Upsert(Item{ID: "busy", Provider: "qoder", Ready: &ready, InFlight: 2, MaxInFlight: 4, Models: []string{"m"}, Weight: 99})
	p.Upsert(Item{ID: "idle", Provider: "qoder", Ready: &ready, InFlight: 0, MaxInFlight: 4, Models: []string{"m"}, Weight: 1})
	got, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || got.ID != "idle" {
		t.Fatalf("pool least-busy got=%+v ok=%v", got, ok)
	}
	now := time.Now()
	cands := []route.Candidate{
		candidateFromItem(Item{ID: "busy", Provider: "qoder", Ready: &ready, InFlight: 2, MaxInFlight: 4, Models: []string{"m"}, Weight: 99}, RouteQuery{PublicModel: "m"}, now),
		candidateFromItem(Item{ID: "idle", Provider: "qoder", Ready: &ready, InFlight: 0, MaxInFlight: 4, Models: []string{"m"}, Weight: 1}, RouteQuery{PublicModel: "m"}, now),
	}
	core, err := route.Select(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyLeastBusy}, cands)
	if err != nil || core.ID != got.ID {
		t.Fatalf("core/route least-busy=%+v err=%v pool=%q", core, err, got.ID)
	}
}
