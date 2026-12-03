package executor

import (
	"maps"
	"sync"
	"testing"
	"time"
)

func TestPoolReserveRouteOnlyOneConcurrentSlot(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "account", Models: []string{"model"}, MaxInFlight: 1})
	q := RouteQuery{PublicModel: "model"}
	const contenders = 64
	start := make(chan struct{})
	type decision struct {
		item                       Item
		found, reserved, saturated bool
	}
	results := make(chan decision, contenders)
	for i := 0; i < contenders; i++ {
		go func() {
			<-start
			item, found, reserved, saturated := p.reserveRoute(q)
			results <- decision{item, found, reserved, saturated}
		}()
	}
	close(start)
	winners := 0
	for i := 0; i < contenders; i++ {
		result := <-results
		if result.reserved {
			winners++
			if !result.found || result.saturated || result.item.ID != "account" || result.item.InFlight != 1 || result.item.InFlightSince.IsZero() {
				t.Errorf("bad reservation: %+v", result)
			}
		} else if result.found || !result.saturated || result.item.ID != "" {
			t.Errorf("a losing request should see only saturation, got %+v", result)
		}
	}
	if winners != 1 {
		t.Fatalf("got %d reservations for one slot", winners)
	}
	p.Release("account")
	idle, _ := p.ByID("account")
	if idle.InFlight != 0 || !idle.InFlightSince.IsZero() {
		t.Fatalf("release left a busy slot: %+v", idle)
	}
	reservePoolItem(t, p, q, "account")
	p.Release("account")
}

func TestPoolReserveRouteMissesDoNotCommitRotation(t *testing.T) {
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyWeightedRoundRobin)
	p.Upsert(Item{ID: "a", Weight: 80, MaxInFlight: 1})
	p.Upsert(Item{ID: "b", Weight: 40, MaxInFlight: 1})
	q := RouteQuery{PublicModel: "model"}
	reservePoolItem(t, p, q, "a")
	if !p.Acquire("b") {
		t.Fatal("could not fill the second account")
	}
	key := rotationKey(q)
	beforePicked, beforeRegion, beforeWeights := maps.Clone(p.lastPicked), maps.Clone(p.lastRegion), maps.Clone(p.weightCounter[key])
	if item, found, reserved := p.ReserveRoute(q); found || reserved || item.ID != "" {
		t.Fatalf("saturated route = %q, found=%v reserved=%v", item.ID, found, reserved)
	}
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "model", Cooldown: 2 * time.Hour})
	p.MarkDown("b", time.Hour, "unavailable")
	p.Release("a")
	p.Release("b")
	item, found, reserved := p.ReserveRoute(q)
	if !found || reserved || item.ID != "b" || item.InFlight != 0 || p.RetryAfter(item, q.PublicModel) <= 0 {
		t.Fatalf("cooling route = %+v, found=%v reserved=%v", item, found, reserved)
	}
	if !maps.Equal(beforePicked, p.lastPicked) || !maps.Equal(beforeRegion, p.lastRegion) || !maps.Equal(beforeWeights, p.weightCounter[key]) {
		t.Fatalf("route misses changed the cursor, region latch, or weighted counters: %v %v %v", p.lastPicked, p.lastRegion, p.weightCounter[key])
	}
	p.MarkOK("a", "model")
	p.MarkOK("b", "")
	reservePoolItem(t, p, q, "b")
	p.Release("b")
}

func TestPoolReserveRouteRotatesOnlyWithinLowestUsablePriority(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "c", Region: "global"})
	p.Upsert(Item{ID: "b", Region: "global"})
	p.Upsert(Item{ID: "a", Region: "cn"})
	q := RouteQuery{
		PublicModel: "logical", StrategyOverride: AggregationStrategyPriority,
		ModelResolver: func(Item) string { return "real" },
		PriorityResolver: func(item Item) int {
			if item.ID == "b" {
				return 10
			}
			return 2
		},
	}
	reservePoolItem(t, p, q, "a")
	p.Release("a")
	for _, id := range []string{"a", "c"} {
		p.MarkClassified(id, Classified{Kind: KindRateLimit, Model: "real", Cooldown: time.Hour})
	}
	reservePoolItem(t, p, q, "b")
	p.Release("b")
	for _, id := range []string{"a", "c"} {
		p.MarkOK(id, "real")
	}
	for _, id := range []string{"c", "a", "c"} {
		reservePoolItem(t, p, q, id)
		p.Release(id)
	}
	for i := 0; i < 2; i++ {
		if item, found := p.PickRoute(q); !found || item.ID != "a" || item.InFlight != 0 {
			t.Fatalf("legacy priority pick = %+v found=%v", item, found)
		}
	}
}

func TestPoolReserveRouteModelExclusionAndRouteProbe(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "a", Provider: "workbuddy", Region: "cn", MaxInFlight: 1,
		Models: []string{"Actual-Model", "another"}, ModelAliases: map[string]string{"alias": "Actual-Model"},
	})
	q := RouteQuery{PublicModel: "alias", AllowedProviders: []string{"workbuddy:cn"}}
	item := reservePoolItem(t, p, q, "a")
	if !p.HasRoute(q) || p.HasCapacity(q) {
		t.Fatal("saturation must not erase the route from protocol probes")
	}
	p.Release(item.ID)
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "actual-model", Cooldown: time.Hour})
	if hint, found, reserved := p.ReserveRoute(q); !p.HasRoute(q) || !found || reserved || hint.ID != "a" {
		t.Fatalf("alias missing its real model's cooling hint: %q, found=%v reserved=%v", hint.ID, found, reserved)
	}
	q.ExcludedModels = map[routeModelKey]struct{}{accountRouteModelKey(item, "alias"): {}}
	if hint, found, reserved := p.ReserveRoute(q); p.HasRoute(q) || found || reserved {
		t.Fatalf("excluded model still affects route selection: %q, found=%v reserved=%v", hint.ID, found, reserved)
	}
	display := q
	display.PublicModel = "WorkBuddy: Actual Model"
	if hint, found, reserved := p.ReserveRoute(display); p.HasRoute(display) || found || reserved {
		t.Fatalf("display spelling bypassed the concrete exclusion: %q, found=%v reserved=%v", hint.ID, found, reserved)
	}
	p.MergeQuota("a", &QuotaSnapshot{Exceeded: true})
	if _, blocked := p.QuotaBlockedForModel(q); blocked {
		t.Fatal("excluded model produced a quota diagnostic")
	}
	q.PublicModel = "another"
	if !p.HasRoute(q) || p.HasCapacity(q) {
		t.Fatal("quota should not hide an otherwise matching route")
	}
	otherKey := q
	otherKey.AllowedProviders = []string{"workbuddy:global"}
	if p.HasRoute(otherKey) {
		t.Fatal("route probe escaped the key's allowed region")
	}
	p.MergeQuota("a", nil)
	reservePoolItem(t, p, q, "a")
	p.Release("a")
}

func TestPoolReserveRouteHotUpsertAndReinsertPreserveSlots(t *testing.T) {
	p := NewPool(nil, nil)
	a := Item{ID: "a", MaxInFlight: 1, URL: "old"}
	p.Upsert(a)
	q := RouteQuery{PublicModel: "model"}
	first := reservePoolItem(t, p, q, "a")
	a.URL = "new"
	p.Upsert(a)
	current, _ := p.ByID("a")
	if current.InFlight != 1 || !current.InFlightSince.Equal(first.InFlightSince) || current.URL != "new" {
		t.Fatalf("hot upsert lost either the slot or the new endpoint: %+v", current)
	}
	p.Remove("a")
	if _, found := p.First(); found {
		t.Fatal("removed account is still visible")
	}
	p.Upsert(a)
	if _, found, reserved := p.ReserveRoute(q); found || reserved {
		t.Fatal("reinserted account ignored an outstanding reservation")
	}
	p.Release(first.ID)
	next := reservePoolItem(t, p, q, "a")
	if next.URL != "new" || next.InFlight != 1 {
		t.Fatalf("wrong reservation after old release: %+v", next)
	}
	p.Remove("a")
	p.Release(next.ID)
	p.Upsert(a)
	reservePoolItem(t, p, q, "a")
	p.Release("a")
}

func TestPoolHotUpdatesAndDetachedReadSnapshots(t *testing.T) {
	p := NewPool(nil, nil)
	initial := Item{
		ID: "a", MaxInFlight: 1, Models: make([]string, 0), ProvenModels: []string{"model"},
		NativeModels: map[string]string{"model": "native"}, ModelDownUntil: map[string]time.Time{"model": {}},
	}
	p.Upsert(initial)
	before, _ := p.ByID("a")
	if before.Models == nil {
		t.Fatal("known empty catalog turned into an unknown catalog after cloning")
	}
	p.RemoveModel("a", "model")
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "model", Cooldown: time.Hour})
	if len(before.ProvenModels) != 1 || before.ProvenModels[0] != "model" || before.NativeModels["model"] != "native" || !before.ModelDownUntil["model"].IsZero() {
		t.Fatalf("snapshot changed after mutating live routing state: %+v", before)
	}
	if got := initial.NativeModels["model"]; got != "native" {
		t.Fatalf("pool mutated the caller's input: native model = %q", got)
	}
	q := RouteQuery{PublicModel: "model"}
	const rounds = 200
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Go(func() {
		<-start
		for i := 0; i < rounds; i++ {
			p.Remove("a")
			p.Upsert(initial)
			p.RemoveModel("a", "model")
			p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "model", Cooldown: time.Hour})
			p.MarkOK("a", "model")
		}
	})
	wg.Go(func() {
		<-start
		for i := 0; i < rounds; i++ {
			item, _ := p.First()
			_ = item.ModelDownUntil["model"]
			item, _ = p.PickRoute(q)
			_ = NativeModelID(item, "model")
			for _, item := range p.Items() {
				_ = ItemHasModel(item, "model")
			}
			item, _, reserved := p.ReserveRoute(q)
			if reserved {
				if item.ID != "a" || item.InFlight != 1 {
					t.Errorf("bad reservation during hot update: %+v", item)
				}
				p.Release(item.ID)
			}
		}
	})
	close(start)
	wg.Wait()
	reservePoolItem(t, p, q, "a")
	p.Release("a")
}

func TestPoolRouteSuccessDoesNotEraseNewerFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure Classified
	}{
		{"model", Classified{Kind: KindRateLimit, Model: "model", Cooldown: time.Hour, Message: "new rate limit"}},
		{"account", Classified{Kind: KindAuth, Cooldown: time.Hour, Message: "new auth cooldown"}},
		{"account without cooldown", Classified{Kind: KindAuth, Message: "new auth failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPool(nil, nil)
			p.Upsert(Item{ID: "a", MaxInFlight: 2})
			q := RouteQuery{PublicModel: "model"}
			first := reservePoolItem(t, p, q, "a")
			second := reservePoolItem(t, p, q, "a")
			failed := make(chan struct{})
			done := make(chan struct{})
			go func() {
				<-failed
				p.markRouteOK(first, "model")
				p.Release(first.ID)
				close(done)
			}()
			p.MarkClassified(second.ID, tc.failure)
			p.Release(second.ID)
			want, _ := p.ByID("a")
			close(failed)
			<-done
			got, _ := p.ByID("a")
			if got.StateVersion != want.StateVersion || got.LastError != tc.failure.Message || got.LastKind != want.LastKind ||
				got.ModelLastKind["model"] != want.ModelLastKind["model"] || !got.DownUntil.Equal(want.DownUntil) ||
				!got.ModelDownUntil["model"].Equal(want.ModelDownUntil["model"]) {
				t.Fatalf("late success overwrote the newer failure: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestPoolRouteSuccessRequiresConcreteModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "other", Cooldown: time.Hour})
	item := reservePoolItem(t, p, RouteQuery{PublicModel: "auto"}, "a")
	for _, model := range []string{"", "auto", " AUTO "} {
		p.markRouteOK(item, model)
	}
	got, _ := p.ByID("a")
	if got.StateVersion != item.StateVersion || got.ModelDownUntil["other"].IsZero() || len(got.ProvenModels) != 0 {
		t.Fatalf("auto success modified account or model state: %+v", got)
	}
	p.markRouteOK(item, "model")
	got, _ = p.ByID("a")
	if !itemHasProvenModel(got, "model") || got.ModelDownUntil["other"].IsZero() {
		t.Fatalf("concrete success not recorded independently: %+v", got)
	}
	p.Release("a")
}

func reservePoolItem(t *testing.T, p *Pool, q RouteQuery, id string) Item {
	t.Helper()
	item, found, reserved := p.ReserveRoute(q)
	if !found || !reserved || item.ID != id {
		t.Fatalf("reservation = %q, found=%v reserved=%v; want %q", item.ID, found, reserved, id)
	}
	return item
}
