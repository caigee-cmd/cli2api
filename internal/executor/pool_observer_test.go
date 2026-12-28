package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestPoolObserverIsDataOnly(t *testing.T) {
	var seen Item
	pool := NewPool(nil, nil)
	pool.SetObserver(func(item Item) { seen = item })
	ready := true
	pool.Upsert(Item{
		ID: "acc_1", Ready: &ready,
		Models: []string{"glm-5"}, Catalog: []providers.ModelInfo{{PublicModel: "glm-5"}},
		ProvenModels: []string{"glm-5"}, Quota: &QuotaSnapshot{Total: 100},
	})
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "glm-5", Failover: true})
	if seen.ID != "acc_1" {
		t.Fatalf("observer item = %+v", seen)
	}
	if seen.Catalog != nil || seen.Models != nil || seen.ProvenModels != nil || seen.Quota != nil {
		t.Fatalf("observer snapshot must drop catalog/models/quota: catalog=%v models=%v proven=%v quota=%v",
			seen.Catalog, seen.Models, seen.ProvenModels, seen.Quota)
	}
	if len(seen.ModelDownUntil) == 0 {
		t.Fatal("observer snapshot must keep cooldown maps for persistence")
	}
	pool.MarkOK("acc_1", "glm-5")
	if seen.ID != "acc_1" {
		t.Fatalf("observer item after MarkOK = %+v", seen)
	}
	if seen.Catalog != nil || seen.Models != nil {
		t.Fatalf("MarkOK observer must also drop catalog/models: %#v %#v", seen.Catalog, seen.Models)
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
	// Ready pick had nil cooldown maps; MarkClassified must publish new maps
	// rather than mutating the picked nil/empty header into a live one.
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "glm-5", Failover: true})
	if len(picked.ModelDownUntil) != 0 {
		t.Fatalf("picked snapshot must keep empty cooldowns after live COW write: %+v", picked.ModelDownUntil)
	}
	snapshot, _ := pool.ByID("acc_1")
	pool.MarkClassified("acc_1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Model: "swe-2", Failover: true})
	if len(snapshot.ModelDownUntil) != 1 {
		t.Fatalf("ByID snapshot must keep prior COW map (one model): %+v", snapshot.ModelDownUntil)
	}
	live, _ := pool.ByID("acc_1")
	if len(live.ModelDownUntil) != 2 {
		t.Fatalf("live must hold both model cooldowns: %+v", live.ModelDownUntil)
	}
}
