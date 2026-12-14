package executor

import (
	"testing"
	"time"
)

func TestPoolObserverIsDataOnly(t *testing.T) {
	var seen Item
	pool := NewPool(nil, nil)
	pool.SetObserver(func(item Item) { seen = item })
	ready := true
	pool.Upsert(Item{ID: "acc_1", Ready: &ready})
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "glm-5", Failover: true})
	pool.MarkOK("acc_1", "glm-5")
	if seen.ID != "acc_1" {
		t.Fatalf("observer item = %+v", seen)
	}
}

func TestMarkOKHealthyDoesNotEmit(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "acc_1"})
	calls := 0
	pool.SetObserver(func(Item) { calls++ })
	before, _ := pool.ByID("acc_1")
	pool.MarkOK("acc_1", "glm-5")
	after, _ := pool.ByID("acc_1")
	if calls != 0 {
		t.Fatalf("healthy success must not enqueue persistence, observer calls=%d", calls)
	}
	if after.StateVersion != before.StateVersion {
		t.Fatalf("healthy success bumped StateVersion: %d -> %d", before.StateVersion, after.StateVersion)
	}
}

func TestPickRouteSnapshotDoesNotAliasLiveCooldowns(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "acc_1", Models: []string{"glm-5"}})
	picked, ok := pool.PickRoute(RouteQuery{PublicModel: "glm-5"})
	if !ok {
		t.Fatal("expected a route")
	}
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "glm-5", Failover: true})
	if len(picked.ModelDownUntil) != 0 {
		t.Fatalf("picked snapshot aliases the live cooldown map: %+v", picked.ModelDownUntil)
	}
	snapshot, _ := pool.ByID("acc_1")
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "swe-2", Failover: true})
	if len(snapshot.ModelDownUntil) != 1 {
		t.Fatalf("ByID snapshot aliases the live cooldown map: %+v", snapshot.ModelDownUntil)
	}
}
