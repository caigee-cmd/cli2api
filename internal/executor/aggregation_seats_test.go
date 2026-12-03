package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func reserveAggregateTest(t *testing.T, pool *Pool, plan *AggregatePlan, q RouteQuery) (Item, accounts.AggregationMember) {
	t.Helper()
	item, member, found, reserved := pool.ReserveAggregate(plan, q)
	if !found || !reserved {
		t.Fatalf("aggregate reservation = %q/%q found=%t reserved=%t", item.ID, member.Model, found, reserved)
	}
	pool.Release(item.ID)
	return item, member
}

func TestRoundRobinKeepsDuplicateSeatIDs(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "shared", Provider: "qoder", Region: "global", Models: []string{"a", "b"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationRoundRobin})
	plan.Seats = []accounts.RouteSeat{
		{ID: "same", Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: "a"}},
		{ID: "same", Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: "b"}},
		{ID: "same", Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: "a"}},
	}
	q := RouteQuery{PublicModel: "outer"}
	for i, want := range []string{"a", "b", "a", "a", "b", "a"} {
		item, member := reserveAggregateTest(t, pool, plan, q)
		if item.ID != "shared" || member.Model != want {
			t.Fatalf("pick %d = %s/%s, want shared/%s", i, item.ID, member.Model, want)
		}
	}
}

func TestSeatOrderDoesNotFlattenToModelName(t *testing.T) {
	pool := NewPool(nil, nil)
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
	q := RouteQuery{PublicModel: "outer"}
	item, member := reserveAggregateTest(t, pool, plan, q)
	if item.ID != "z" || member.Model != "model-z" {
		t.Fatalf("first pick = %s/%s", item.ID, member.Model)
	}
	q.ExcludedModels = map[routeModelKey]struct{}{accountRouteModelKey(item, member.Model): {}}
	item, member = reserveAggregateTest(t, pool, plan, q)
	if item.ID != "a" || member.Model != "model-a" {
		t.Fatalf("second pick = %s/%s", item.ID, member.Model)
	}
}

func TestCompiledPriorityGroupRotatesWithinItsTier(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "z-top-a", Provider: "qoder", Models: []string{"a"}})
	pool.Upsert(Item{ID: "y-top-b", Provider: "qoder", Models: []string{"b"}})
	pool.Upsert(Item{ID: "a-low-c", Provider: "qoder", Models: []string{"c"}})
	pool.Upsert(Item{ID: "tail", Provider: "workbuddy", Models: []string{"tail"}})
	const doc = `{"version":1,"steps":[{"id":"group","kind":"group","aggregation_id":"inner"},{"id":"fallback","kind":"member","provider":"workbuddy","model":"tail"}]}`
	inner := accounts.Aggregation{ID: "inner", Enabled: true, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "a", Priority: 4},
		{Provider: "qoder", Model: "b", Priority: 4},
		{Provider: "qoder", Model: "c", Priority: 7},
	}}
	agg, seats, _, err := accounts.CompilePipeline(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationPriority, Document: doc}, map[string]accounts.Aggregation{inner.ID: inner}, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := NewAggregatePlan(agg)
	plan.Seats = seats
	q := RouteQuery{PublicModel: "outer"}
	for i, want := range []string{"b", "a", "b", "a"} {
		_, member := reserveAggregateTest(t, pool, plan, q)
		if member.Model != want || member.Priority != 4 {
			t.Fatalf("pick %d = %+v, want member %s from tier 4", i, member, want)
		}
	}
	q.ExcludedModels = map[routeModelKey]struct{}{{AccountID: "z-top-a", Model: "a"}: {}, {AccountID: "y-top-b", Model: "b"}: {}}
	_, member := reserveAggregateTest(t, pool, plan, q)
	if member.Model != "c" || member.Priority != 7 {
		t.Fatalf("after tier 4 depletion picked %+v, want inner tier 7", member)
	}
	q.ExcludedModels[routeModelKey{AccountID: "a-low-c", Model: "c"}] = struct{}{}
	_, member = reserveAggregateTest(t, pool, plan, q)
	if member.Model != "tail" {
		t.Fatalf("after exhausting the inner group picked %+v, want outer fallback", member)
	}
}

func TestAggregateSeatCursorAdvancesOnlyForAvailableReservations(t *testing.T) {
	pool := NewPool(nil, nil)
	for _, id := range []string{"a", "b", "c"} {
		pool.Upsert(Item{ID: id, Provider: "qoder", Models: []string{id}, MaxInFlight: 1})
	}
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationRoundRobin})
	for _, id := range []string{"a", "b", "c"} {
		plan.Seats = append(plan.Seats, accounts.RouteSeat{ID: id, Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: id}})
	}
	q := RouteQuery{PublicModel: "outer"}
	if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "a" {
		t.Fatalf("first pick = %q, want a", item.ID)
	}
	for _, id := range []string{"a", "b", "c"} {
		if !pool.Acquire(id) {
			t.Fatalf("could not fill %s", id)
		}
	}
	if miss := pool.selectAggregate(plan, q, true); miss.Available || !miss.Saturated || !miss.HasRoute {
		t.Fatalf("saturated reservation = %+v", miss)
	}
	if !pool.HasAggregateRoute(plan, q) {
		t.Fatal("saturation must not hide capability")
	}
	pool.Release("c")
	if probe := pool.selectAggregate(plan, q, false); !probe.Available || probe.Item.ID != "c" || probe.Item.InFlight != 0 {
		t.Fatalf("read-only probe = %+v", probe)
	}
	pool.Release("b")
	if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "b" {
		t.Fatalf("after miss and probes pick = %q, want b after a", item.ID)
	}
	pool.Release("a")
}

func TestAggregateSeatCursorCommitsTheWinnerNotTheStart(t *testing.T) {
	pool := NewPool(nil, nil)
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationRoundRobin})
	for _, id := range []string{"a", "b", "c"} {
		pool.Upsert(Item{ID: id, Provider: "qoder", Models: []string{id}, MaxInFlight: 1})
		plan.Seats = append(plan.Seats, accounts.RouteSeat{ID: id, Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: id}})
	}
	q := RouteQuery{PublicModel: "outer"}
	if !pool.Acquire("a") {
		t.Fatal("could not saturate a")
	}
	if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "b" {
		t.Fatalf("with a saturated pick = %q, want b", item.ID)
	}
	pool.Release("a")
	if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "c" {
		t.Fatalf("after b was reserved pick = %q, want c", item.ID)
	}
}

func TestCompiledMultiAccountFillFirstKeepsSelectedScope(t *testing.T) {
	const memberStep = `{"id":"selected","kind":"member","provider":"qoder","model":"model","weight":450,"account_ids":["z-checked","a-checked","z-checked"]}`
	inner := accounts.Aggregation{ID: "inner", Enabled: true, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "no-ready-model"}}}
	for _, tc := range []struct {
		name  string
		steps string
	}{
		{name: "flat", steps: memberStep},
		{name: "nested", steps: memberStep + `,{"id":"group","kind":"group","aggregation_id":"inner"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			for _, id := range []string{"a-checked", "z-checked", "0-unchecked"} {
				pool.Upsert(Item{ID: id, Provider: "qoder", Models: []string{"model"}, MaxInFlight: 1})
			}
			compiled, seats, _, err := accounts.CompilePipeline(accounts.Aggregation{
				ID: "logical", Strategy: accounts.AggregationFillFirst, Document: `{"version":1,"steps":[` + tc.steps + `]}`,
			}, map[string]accounts.Aggregation{inner.ID: inner}, "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			plan := NewAggregatePlan(compiled)
			plan.Seats = seats
			q := RouteQuery{PublicModel: plan.ID}
			first, _ := reserveAggregateTest(t, pool, plan, q)
			if first.ID != "a-checked" && first.ID != "z-checked" {
				t.Fatalf("picked unchecked account %s", first.ID)
			}
			if item, member := reserveAggregateTest(t, pool, plan, q); item.ID != first.ID || member.Weight != 450 {
				t.Fatalf("equal-weight fill-first did not retain its winner and configured weight: %s, %+v", item.ID, member)
			}
			fill := func(id string) {
				if !pool.Acquire(id) {
					t.Fatalf("could not fill %s", id)
				}
				t.Cleanup(func() { pool.Release(id) })
			}
			fill(first.ID)
			second, _ := reserveAggregateTest(t, pool, plan, q)
			if second.ID == first.ID || (second.ID != "a-checked" && second.ID != "z-checked") {
				t.Fatalf("with %s full, got %s instead of the other checked account", first.ID, second.ID)
			}
			fill(second.ID)
			if result := pool.selectAggregate(plan, q, true); result.Available || !result.Saturated || !result.HasRoute {
				t.Fatalf("saturated selected accounts must not broaden the route: %+v", result)
			}
		})
	}
}

func compileAggregateSeatTest(t *testing.T, strategy accounts.AggregationStrategy) *AggregatePlan {
	t.Helper()
	const doc = `{"version":1,"steps":[{"id":"group","kind":"group","aggregation_id":"inner"},{"id":"direct","kind":"member","provider":"qoder","model":"direct"}]}`
	inner := accounts.Aggregation{ID: "inner", Enabled: true, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "chosen", Priority: 0},
		{Provider: "qoder", Model: "unchosen", Priority: 1},
	}}
	compiled, seats, _, err := accounts.CompilePipeline(accounts.Aggregation{ID: "outer", Strategy: strategy, Document: doc}, map[string]accounts.Aggregation{inner.ID: inner}, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := NewAggregatePlan(compiled)
	plan.Seats = seats
	return plan
}

func TestAggregateNestedQuotaRanksTheChildStrategyWinner(t *testing.T) {
	pool := NewPool(nil, nil)
	for model, remaining := range map[string]float64{"chosen": 90, "unchosen": 10, "direct": 50} {
		pool.Upsert(Item{ID: model, Provider: "qoder", Models: []string{model}, Quota: &accounts.QuotaSnapshot{Total: 100, Remaining: remaining}})
	}
	for strategy, want := range map[accounts.AggregationStrategy]string{
		accounts.AggregationLeastQuotaFirst: "direct",
		accounts.AggregationMostQuotaFirst:  "chosen",
	} {
		t.Run(string(strategy), func(t *testing.T) {
			plan := compileAggregateSeatTest(t, strategy)
			item, member := reserveAggregateTest(t, pool, plan, RouteQuery{PublicModel: "outer"})
			if item.ID != want || member.Model != want {
				t.Fatalf("picked %s/%s, want %s from child strategy winners", item.ID, member.Model, want)
			}
		})
	}
}

func TestAggregateNestedFEFORanksTheChildStrategyWinner(t *testing.T) {
	pool := NewPool(nil, nil)
	now := time.Now()
	for model, in := range map[string]time.Duration{"chosen": 72 * time.Hour, "unchosen": 24 * time.Hour, "direct": 48 * time.Hour} {
		pool.Upsert(Item{ID: model, Provider: "qoder", Models: []string{model}, Quota: &accounts.QuotaSnapshot{Packages: []accounts.QuotaPackage{
			{Scope: accounts.QuotaPackageScopeAccountFEFO, Unit: "credits", Remain: 1, EndsAt: now.Add(in).Unix()},
		}}})
	}
	plan := compileAggregateSeatTest(t, accounts.AggregationFEFOStrategy)
	q := RouteQuery{PublicModel: "outer"}
	result := pool.selectAggregate(plan, q, true)
	if !result.Available || !result.FEFO || result.Item.ID != "direct" || result.Member.Model != "direct" {
		t.Fatalf("first pick = %+v, want direct in the outer FEFO path", result)
	}
	pool.Release(result.Item.ID)
	q.ExcludedModels = map[routeModelKey]struct{}{accountRouteModelKey(result.Item, result.Member.Model): {}}
	item, member := reserveAggregateTest(t, pool, plan, q)
	if item.ID != "chosen" || member.Model != "chosen" {
		t.Fatalf("next pick = %s/%s, want the child's top-priority member", item.ID, member.Model)
	}
}

func TestAggregateNestedQuotaAndFEFOConsiderEveryDirectAccount(t *testing.T) {
	for _, tc := range []struct {
		strategy accounts.AggregationStrategy
		worst    float64
		best     float64
	}{
		{accounts.AggregationLeastQuotaFirst, 90, 10},
		{accounts.AggregationMostQuotaFirst, 10, 90},
		{accounts.AggregationFEFOStrategy, 50, 50},
	} {
		t.Run(string(tc.strategy), func(t *testing.T) {
			pool := NewPool(nil, nil)
			now := time.Now()
			add := func(id, model string, ratio float64, days time.Duration) {
				pool.Upsert(Item{ID: id, Provider: "qoder", Models: []string{model}, MaxInFlight: 1, Quota: &accounts.QuotaSnapshot{
					Total: 100, Remaining: ratio, Packages: []accounts.QuotaPackage{fefoPack(1, now.Add(days*24*time.Hour).Unix())},
				}})
			}
			add("a-direct", "direct", tc.worst, 3)
			add("z-direct", "direct", tc.best, 1)
			add("middle", "chosen", 50, 2)
			plan := compileAggregateSeatTest(t, tc.strategy)
			q := RouteQuery{PublicModel: plan.ID}
			flat := *plan
			flat.Seats = nil // same models and accounts, with no nested seat boundary
			if result := pool.selectAggregate(&flat, q, false); !result.Available || result.Item.ID != "z-direct" {
				t.Fatalf("flat picked %q, want z-direct", result.Item.ID)
			}
			for i := 0; i < 2; i++ {
				item, _ := reserveAggregateTest(t, pool, plan, q)
				if item.ID != "z-direct" {
					t.Fatalf("nested pick %d = %s, want z-direct as in the flat route; a direct member has no separate child strategy", i, item.ID)
				}
			}
			if !pool.Acquire("z-direct") {
				t.Fatal("could not fill the best direct account")
			}
			t.Cleanup(func() { pool.Release("z-direct") })
			if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "middle" {
				t.Fatalf("with z-direct full, picked %s, want middle", item.ID)
			}
		})
	}
}

func TestAggregateFEFOOnlyReportsTheSelectedChildPath(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "fefo", Provider: "qoder", Models: []string{"fefo"}})
	pool.Upsert(Item{ID: "direct", Provider: "qoder", Models: []string{"direct"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationRoundRobin})
	plan.Seats = []accounts.RouteSeat{
		{ID: "group", Kind: "group", GroupID: "child", GroupStrategy: accounts.AggregationFEFOStrategy, GroupMembers: []accounts.AggregationMember{{Provider: "qoder", Model: "fefo"}}},
		{ID: "direct", Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: "direct"}},
	}
	q := RouteQuery{PublicModel: "outer"}
	for _, want := range []string{"fefo", "direct", "fefo"} {
		result := pool.selectAggregate(plan, q, true)
		if !result.Available || result.Member.Model != want || result.FEFO != (want == "fefo") {
			t.Fatalf("pick = %+v, want %s and its own path's FEFO flag", result, want)
		}
		pool.Release(result.Item.ID)
	}
}
