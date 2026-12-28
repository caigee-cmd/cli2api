package executor

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func expiringQuotaSnapshot(now time.Time) *accounts.QuotaSnapshot {
	return &accounts.QuotaSnapshot{
		Remaining: 100, Total: 100, FetchedAt: now.Format(time.RFC3339),
		Packages: []accounts.QuotaPackage{{
			Remain: 100, Scope: accounts.QuotaPackageScopeAccountFEFO,
			EndsAt: now.Add(24 * time.Hour).Unix(),
		}},
	}
}

func countAdaptivePicks(t *testing.T, p *Pool, q RouteQuery, picks int) map[string]int {
	t.Helper()
	// Replay a complete evenly spaced set of draws rather than accepting a
	// probabilistic failure on the live scheduler.
	original := adaptiveRandFloat64
	t.Cleanup(func() { adaptiveRandFloat64 = original })
	draw := 0
	adaptiveRandFloat64 = func() float64 {
		draw++
		return (float64(draw) - 0.5) / float64(picks)
	}
	counts := map[string]int{}
	for i := 0; i < picks; i++ {
		item, ok := p.PickRoute(q)
		if !ok {
			t.Fatal("adaptive route returned no candidate")
		}
		counts[item.ID]++
	}
	return counts
}

// The live pick path is core/route.SelectStateful, so the expiring-credit
// urgency (R28) must reach it. Two accounts with equal weight: without the
// boost the split is even, with it the expiring account must win clearly.
func TestLiveAdaptivePickAppliesExpiringCreditBoost(t *testing.T) {
	now := time.Now().UTC()
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "plain", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"}})
	p.Upsert(Item{ID: "expiring", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"}, Quota: expiringQuotaSnapshot(now)})

	const picks = 2000
	counts := countAdaptivePicks(t, p, RouteQuery{PublicModel: "paid", ProviderFilter: "workbuddy"}, picks)
	if counts["expiring"] < picks*70/100 {
		t.Fatalf("expiring-credit account picked %d of %d (plain=%d): the live adaptive path must apply the quota boost",
			counts["expiring"], picks, counts["plain"])
	}
}

func TestLiveAdaptiveQuotaBoundaryReplay(t *testing.T) {
	for _, state := range []string{"missing", "unparseable", "expired", "distant", "fresh"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC()
				quota := expiringQuotaSnapshot(now)
				switch state {
				case "missing":
					quota = nil
				case "unparseable":
					quota.FetchedAt = "unknown"
				case "expired":
					quota.Packages[0].EndsAt = now.Unix()
				case "distant":
					quota.Packages[0].EndsAt = now.Add(adaptiveQuotaHorizon + time.Second).Unix()
				}
				p := NewPool(nil, nil)
				p.SetRoutingStrategy(RoutingStrategyAdaptive)
				p.Upsert(Item{ID: "a", Provider: "workbuddy", Models: []string{"paid"}, Weight: 1})
				p.Upsert(Item{ID: "b", Provider: "workbuddy", Models: []string{"paid"}, Weight: 1, Quota: quota})
				counts := countAdaptivePicks(t, p, RouteQuery{PublicModel: "paid", ProviderFilter: "workbuddy"}, 1000)
				if state == "fresh" && counts["b"] < 900 || state != "fresh" && counts["b"] > 500 {
					t.Fatalf("%s quota distribution: %v", state, counts)
				}
			})
		})
	}
}

// A stale snapshot must not bias the live pick.
func TestLiveAdaptivePickIgnoresStaleQuota(t *testing.T) {
	now := time.Now().UTC()
	ready := boolPtr(true)
	stale := expiringQuotaSnapshot(now)
	stale.FetchedAt = now.Add(-2 * adaptiveQuotaFreshness).Format(time.RFC3339)

	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "plain", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"}})
	p.Upsert(Item{ID: "stale", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"}, Quota: stale})

	const picks = 2000
	counts := countAdaptivePicks(t, p, RouteQuery{PublicModel: "paid", ProviderFilter: "workbuddy"}, picks)
	if counts["stale"] > picks*65/100 {
		t.Fatalf("stale-quota account picked %d of %d (plain=%d): stale data must not boost",
			counts["stale"], picks, counts["plain"])
	}
}

// Free models spend no credits, so they must not create urgency on the live
// path either.
func TestLiveAdaptivePickIgnoresFreeModelQuota(t *testing.T) {
	now := time.Now().UTC()
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "plain", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"}})
	p.Upsert(Item{
		ID: "free", Provider: "workbuddy", Ready: ready, Weight: 1, Models: []string{"paid"},
		FreeModels: []string{"paid"}, Quota: expiringQuotaSnapshot(now),
	})

	const picks = 2000
	counts := countAdaptivePicks(t, p, RouteQuery{PublicModel: "paid", ProviderFilter: "workbuddy"}, picks)
	if counts["free"] > picks*65/100 {
		t.Fatalf("free-model account picked %d of %d (plain=%d): free models must not boost",
			counts["free"], picks, counts["plain"])
	}
}
