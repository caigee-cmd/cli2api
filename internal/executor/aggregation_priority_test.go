package executor

import (
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestAggregateFlatPriorityRotatesOnlyWithinAvailableTier(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a-top", Provider: "qoder", Models: []string{"top"}})
	pool.Upsert(Item{ID: "b-top", Provider: "qoder", Models: []string{"top"}})
	pool.Upsert(Item{ID: "0-lower", Provider: "qoder", Models: []string{"lower"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "top", Priority: 0},
		{Provider: "qoder", Model: "lower", Priority: 1},
	}})
	q := RouteQuery{PublicModel: "logical"}
	assertAccount := func(want string) {
		t.Helper()
		if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != want {
			t.Fatalf("pick = %q, want %q", item.ID, want)
		}
	}
	for _, want := range []string{"a-top", "b-top", "a-top", "b-top"} {
		assertAccount(want)
	}
	for _, id := range []string{"a-top", "b-top"} {
		pool.MarkClassified(id, Classified{Kind: KindRateLimit, Model: "top", Cooldown: time.Minute})
	}
	assertAccount("0-lower")
	for _, id := range []string{"a-top", "b-top"} {
		pool.MarkOK(id, "top")
	}
	assertAccount("a-top")
}

func TestAggregateFlatSelectsSecondModelOnSameAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "shared", Provider: "qoder", Models: []string{"model-a", "model-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "model-a", Priority: 0},
		{Provider: "qoder", Model: "model-b", Priority: 1},
	}})
	q := RouteQuery{PublicModel: "logical"}
	a, memberA := reserveAggregateTest(t, pool, plan, q)
	if memberA.Model != "model-a" {
		t.Fatalf("first pick = %+v, want model-a", memberA)
	}
	q.ExcludedModels = map[routeModelKey]struct{}{accountRouteModelKey(a, memberA.Model): {}}
	b, memberB := reserveAggregateTest(t, pool, plan, q)
	if b.ID != a.ID || memberB.Model != "model-b" {
		t.Fatalf("after excluding model-a pick = %s/%s, want %s/model-b", b.ID, memberB.Model, a.ID)
	}
	q.ExcludedModels = nil
	pool.MarkClassified(a.ID, Classified{Kind: KindRateLimit, Model: "model-a", Cooldown: 10 * time.Minute})
	b, memberB = reserveAggregateTest(t, pool, plan, q)
	if b.ID != a.ID || memberB.Model != "model-b" {
		t.Fatalf("with model-a cooling pick = %s/%s, want %s/model-b", b.ID, memberB.Model, a.ID)
	}
	pool.MarkClassified(b.ID, Classified{Kind: KindRateLimit, Model: "model-b", Cooldown: time.Minute})
	peek := pool.selectAggregate(plan, q, true)
	if peek.Available || peek.Item.ID != a.ID || peek.Member.Model != "model-b" || peek.RetryAfter <= 0 || peek.RetryAfter > time.Minute || peek.Item.InFlight != 0 {
		t.Fatalf("cooling hint = %+v, want model-b's earlier release and no slot", peek)
	}
	if !pool.HasAggregateRoute(plan, q) {
		t.Fatal("cooldowns must not hide aggregate capability")
	}
}

func TestAggregateAccountSpecificMemberRetainsPriorityForAliasTarget(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"model-a"}, ModelAliases: map[string]string{"alias-a": "model-a"}})
	pool.Upsert(Item{ID: "b", Provider: "qoder", Models: []string{"model-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "alias-a", Priority: 0, Weight: 100},
		{Provider: "qoder", Model: "model-b", Priority: 1, Weight: 100},
		{Provider: "qoder", Model: "model-a", AccountID: "a", Priority: 2, Weight: 400},
	}})
	q := RouteQuery{PublicModel: "logical"}
	if item, _ := reserveAggregateTest(t, pool, plan, q); item.ID != "b" {
		t.Fatalf("pick = %q, want b before a's account-specific tier", item.ID)
	}
	q.ExcludedModels = map[routeModelKey]struct{}{{AccountID: "b", Model: "model-b"}: {}}
	item, member := reserveAggregateTest(t, pool, plan, q)
	if item.ID != "a" || member.Model != "model-a" || member.Priority != 2 || member.Weight != 400 {
		t.Fatalf("selected = %s %+v, want account-specific member", item.ID, member)
	}
	q.ExcludedModels[accountRouteModelKey(item, "alias-a")] = struct{}{}
	if pool.HasAggregateRoute(plan, q) {
		t.Fatal("an alternate spelling must not reintroduce the already tried account/model")
	}
}

func TestAggregateFlatRoundRobinCountsAliasTargetOncePerAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	aliases := map[string]string{"alias": "model-a", "alternate": "model-a"}
	pool.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"model-a", "model-b"}, ModelAliases: aliases})
	pool.Upsert(Item{ID: "b", Provider: "qoder", Models: []string{"model-a"}, ModelAliases: aliases})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationRoundRobin, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "alias"},
		{Provider: "qoder", Model: "alternate"},
		{Provider: "qoder", Model: "model-a", AccountID: "a"},
		{Provider: "qoder", Model: "model-b", AccountID: "a"},
	}})
	q := RouteQuery{PublicModel: plan.ID}
	for i, want := range []string{"a/model-a", "a/model-b", "b/alias", "a/model-a", "a/model-b", "b/alias"} {
		item, member := reserveAggregateTest(t, pool, plan, q)
		if got := item.ID + "/" + member.Model; got != want {
			t.Fatalf("pick %d = %q, want %q", i, got, want)
		}
	}
	a, _ := pool.ByID("a")
	b, _ := pool.ByID("b")
	q.ExcludedModels = map[routeModelKey]struct{}{accountRouteModelKey(a, "alias"): {}, accountRouteModelKey(b, "alternate"): {}}
	item, member := reserveAggregateTest(t, pool, plan, q)
	if item.ID != "a" || member.Model != "model-b" {
		t.Fatalf("with model-a excluded for both accounts, picked %s/%s, want a/model-b", item.ID, member.Model)
	}
}

func TestAggregatePriorityBudgetDoesNotSkipRemainingTierMembers(t *testing.T) {
	pool := NewPool(nil, nil)
	for _, id := range []string{"a-top", "b-top", "c-top"} {
		pool.Upsert(Item{ID: id, Provider: "qoder", Region: "global", Models: []string{"top"}})
	}
	pool.Upsert(Item{ID: "lower", Provider: "qoder", Region: "global", Models: []string{"lower"}})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2, Members: []accounts.AggregationMember{
		{Provider: "qoder", Model: "top", Priority: 0},
		{Provider: "qoder", Model: "lower", Priority: 1},
	}})
	ex := NewChatExecutor(pool, "")
	loop := ex.newRouteLoop(RouteInput{AggregatePlan: plan, PublicModel: "logical"}, "logical", nil)
	for i, want := range []string{"a-top", "b-top"} {
		target, attempt, err := loop.pickNextReserved(ex)
		if err != nil {
			t.Fatal(err)
		}
		ex.releaseInFlight("", target.item.ID)
		if attempt != i || target.item.ID != want || target.memberModel != "top" {
			t.Fatalf("attempt %d = %s/%s (index %d), want %s/top", i, target.item.ID, target.memberModel, attempt, want)
		}
		if retry := loop.failover(ex, target, target.item.ID, Classified{Failover: true}, nil); retry != (i == 0) {
			t.Fatalf("attempt %d retry=%t, cap must remain 2 across all tiers", i, retry)
		}
	}
	if item, _ := reserveAggregateTest(t, pool, plan, RouteQuery{PublicModel: "logical"}); item.ID != "c-top" {
		t.Fatalf("next request picks %q, want untried c-top in the best tier", item.ID)
	}
}

func TestAggregateSharedAccountCapacityIsAtomicAcrossMembers(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "shared", Provider: "qoder", Models: []string{"a", "b"}, MaxInFlight: 1})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationRoundRobin})
	for _, model := range []string{"a", "b"} {
		plan.Seats = append(plan.Seats, accounts.RouteSeat{ID: model, Kind: "member", Member: accounts.AggregationMember{Provider: "qoder", Model: model}})
	}
	q := RouteQuery{PublicModel: "logical"}
	const n = 16
	results := make(chan aggregateRouteResult, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- pool.selectAggregate(plan, q, true)
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	winners := 0
	for result := range results {
		if result.Available {
			if result.Member.Model != "a" {
				t.Fatalf("winning initial model = %q, want a", result.Member.Model)
			}
			winners++
		} else if !result.Saturated {
			t.Fatalf("losing reservation should report capacity, got %+v", result)
		}
	}
	if item, _ := pool.ByID("shared"); winners != 1 || item.InFlight != 1 {
		t.Fatalf("winners=%d, account in-flight=%d; want one atomic reservation", winners, item.InFlight)
	}
	pool.Release("shared")
	if _, member := reserveAggregateTest(t, pool, plan, q); member.Model != "b" {
		t.Fatalf("failed reservations moved the cursor: pick = %q, want b", member.Model)
	}
}
