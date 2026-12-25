package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// An account whose paid quota is exhausted can still serve a model the provider
// prices at zero: a free model spends no credits, so the upstream does not
// reject it. Filtering such an account out on quota alone would leave a
// zero-credit account off a route that in fact works.
func TestPickRouteKeepsExhaustedAccountForFreeModel(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc-exhausted",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"qwen3.8-flash", "ultimate"},
		FreeModels: []string{"qwen3.8-flash"},
		Quota:      &QuotaSnapshot{Exceeded: true, Total: 0},
	})

	free := RouteQuery{PublicModel: "qwen3.8-flash"}
	item, ok := pool.PickRoute(free)
	if !ok {
		t.Fatal("free model: PickRoute returned no account, want the exhausted one")
	}
	if item.ID != "acc-exhausted" {
		t.Fatalf("free model: picked %q, want acc-exhausted", item.ID)
	}

	paid := RouteQuery{PublicModel: "ultimate"}
	if _, ok := pool.PickRoute(paid); ok {
		t.Fatal("paid model: PickRoute returned the exhausted account, want none")
	}
}

// A quota failure from a paid request must not make a known-free model
// unroutable for the rest of the cooldown window.
func TestPickRouteFreeModelSurvivesAccountQuotaCooldown(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"free-one", "paid-one"},
		FreeModels: []string{"free-one"},
	})
	pool.MarkClassified("acc", Classified{
		Kind: KindQuota, Cooldown: time.Hour, Message: "quota exhausted",
		Source: CooldownSourceUpstream,
	})
	free, ok := pool.PickRoute(RouteQuery{PublicModel: "free-one"})
	if !ok {
		t.Fatal("free model was blocked by an account quota cooldown")
	}
	if retryAfter := pool.RetryAfter(free, "free-one"); retryAfter != 0 {
		t.Fatalf("free model RetryAfter = %s, want 0 during quota-only cooldown", retryAfter)
	}
	if _, err := (ChatExecutor{Pool: pool}).pick("request", "", "", "", "free-one", nil, nil, nil, nil); err != nil {
		t.Fatalf("executor pick rejected free model during quota-only cooldown: %v", err)
	}
	paid, ok := pool.PickRoute(RouteQuery{PublicModel: "paid-one"})
	if ok && pool.RetryAfter(paid, "paid-one") <= 0 {
		t.Fatalf("paid model leaked through an account quota cooldown: %+v", paid)
	}
	if pool.HasCapacity(RouteQuery{PublicModel: "paid-one"}) {
		t.Fatal("HasCapacity accepted a paid model during account quota cooldown")
	}
	if got := pool.ReadyItems(RouteQuery{PublicModel: "paid-one"}); len(got) != 0 {
		t.Fatalf("ReadyItems paid route = %+v, want none", got)
	}
	if !pool.HasCapacity(RouteQuery{PublicModel: "free-one"}) {
		t.Fatal("HasCapacity rejected the free model during quota cooldown")
	}
	if got := pool.ReadyItems(RouteQuery{PublicModel: "free-one"}); len(got) != 1 {
		t.Fatalf("ReadyItems free route = %+v, want one account", got)
	}
}

func TestRestrictedAutoChoosesConfirmedFreeModelForPaidQuotaBlocks(t *testing.T) {
	tests := []struct {
		name          string
		quota         *QuotaSnapshot
		creditFloor   float64
		percentFloor  float64
		quotaCooldown bool
		fefo          bool
	}{
		{
			name:  "exceeded",
			quota: &QuotaSnapshot{Exceeded: true},
		},
		{
			name:        "credit floor",
			quota:       &QuotaSnapshot{Remaining: 10, Total: 100, Unit: "credits"},
			creditFloor: 10,
		},
		{
			name:         "percent floor",
			quota:        &QuotaSnapshot{Remaining: 20, Total: 100, Unit: "percent"},
			percentFloor: 20,
		},
		{
			name:          "nil quota with upstream quota cooldown",
			quotaCooldown: true,
		},
		{
			name: "FEFO depleted",
			quota: &QuotaSnapshot{
				Remaining: 100,
				Total:     100,
				Unit:      "credits",
				Packages: []accounts.QuotaPackage{{
					Scope: accounts.QuotaPackageScopeAccountFEFO,
					Unit:  "credits",
				}},
			},
			fefo: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			if tc.fefo {
				pool.SetRoutingStrategy(RoutingStrategyFEFO)
			}
			pool.SetDefaultCreditFloor(tc.creditFloor)
			pool.SetDefaultPercentFloor(tc.percentFloor)
			pool.Upsert(Item{
				ID: "restricted", Provider: "qoder", Region: "global",
				Models: []string{"disabled-free-model", "paid-model", "free-public"},
				// disabled-free-model is confirmed free but outside the key
				// allowlist. It must not make auto routable.
				EnabledModels: []string{"paid-model", "free-public"}, ModelsRestricted: true,
				FreeModels:   []string{"disabled-free-model", "free-public"},
				NativeModels: map[string]string{"free-public": "free-native"},
				Quota:        tc.quota,
			})
			if tc.quotaCooldown {
				pool.MarkClassified("restricted", Classified{
					Kind: KindQuota, Cooldown: time.Hour, Source: CooldownSourceUpstream,
				})
			}

			assertRestrictedAutoUsesOnlyFreeMember(t, pool, "free-native", "paid-model")
			if pool.HasCapacity(RouteQuery{PublicModel: "disabled-free-model"}) {
				t.Fatal("free model outside the key allowlist became routable")
			}
		})
	}
}

func assertRestrictedAutoUsesOnlyFreeMember(t *testing.T, pool *Pool, wantNative, paidModel string) Item {
	t.Helper()
	item, ok := pool.PickRoute(RouteQuery{PublicModel: "auto"})
	if !ok {
		t.Fatal("auto route was blocked although an enabled, confirmed-free member can serve")
	}
	if got := AccountModelID(item, "auto"); got != wantNative {
		t.Fatalf("auto selected %q, want confirmed free native model %q", got, wantNative)
	}
	if got := pool.CooldownModelID(item.ID, "auto"); got != wantNative {
		t.Fatalf("auto cooldown model = %q, want confirmed free native model %q", got, wantNative)
	}
	if retry := pool.RetryAfter(item, "auto"); retry != 0 {
		t.Fatalf("free auto RetryAfter=%s, want 0", retry)
	}
	if !pool.HasCapacity(RouteQuery{PublicModel: "auto"}) {
		t.Fatal("HasCapacity rejected the free auto route")
	}
	if pool.HasCapacity(RouteQuery{PublicModel: paidModel}) {
		t.Fatalf("paid member %q leaked through the restricted auto exemption", paidModel)
	}
	if paid, ok := pool.PickRoute(RouteQuery{PublicModel: paidModel}); ok && pool.RetryAfter(paid, paidModel) == 0 {
		t.Fatalf("paid member %q was returned as a dispatchable route", paidModel)
	}
	if got := pool.ReadyItems(RouteQuery{PublicModel: paidModel}); len(got) != 0 {
		t.Fatalf("ReadyItems(%q)=%+v, want none", paidModel, got)
	}
	if _, err := (ChatExecutor{Pool: pool}).pick("request", "", "", "", "auto", nil, nil, nil, nil); err != nil {
		t.Fatalf("executor pick rejected free auto route: %v", err)
	}
	return item
}

func TestRestrictedAutoNeedsEnabledCatalogConfirmedFreeMember(t *testing.T) {
	tests := []struct {
		name          string
		enabledModels []string
		freeModels    []string
	}{
		{
			name:          "unknown price",
			enabledModels: []string{"paid-model", "unpriced-model"},
		},
		{
			name:          "free model outside key allowlist",
			enabledModels: []string{"paid-model"},
			freeModels:    []string{"free-model"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			pool.Upsert(Item{
				ID: "restricted", Provider: "qoder", Region: "global",
				Models:        []string{"paid-model", "unpriced-model", "free-model"},
				EnabledModels: tc.enabledModels, ModelsRestricted: true,
				FreeModels: tc.freeModels, Quota: &QuotaSnapshot{Exceeded: true},
			})
			if _, ok := pool.PickRoute(RouteQuery{PublicModel: "auto"}); ok {
				t.Fatal("restricted auto routed without an enabled catalog-confirmed free member")
			}
			if pool.HasCapacity(RouteQuery{PublicModel: "paid-model"}) {
				t.Fatal("paid member leaked while auto output was blocked")
			}
		})
	}
}

func TestRestrictedAutoDoesNotFallBackToPaidWhenFreeMemberIsCooling(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID: "restricted", Provider: "qoder", Region: "global",
		Models:        []string{"paid-model", "free-public"},
		EnabledModels: []string{"paid-model", "free-public"}, ModelsRestricted: true,
		FreeModels:   []string{"free-public"},
		NativeModels: map[string]string{"free-public": "free-native"},
		Quota:        &QuotaSnapshot{Exceeded: true},
	})
	pool.MarkClassified("restricted", Classified{
		Kind: KindRateLimit, Model: "free-native", Cooldown: time.Hour,
	})
	if _, ok := pool.PickRoute(RouteQuery{PublicModel: "auto"}); ok {
		t.Fatal("auto bypassed the free member's model-level cooldown")
	}
	if pool.HasCapacity(RouteQuery{PublicModel: "paid-model"}) {
		t.Fatal("paid member leaked after the only free member entered cooldown")
	}
	item, ok := pool.ByID("restricted")
	if !ok {
		t.Fatal("restricted account missing")
	}
	if got := AccountModelID(item, "auto"); got != "" {
		t.Fatalf("AccountModelID(auto)=%q after free cooldown, want no paid fallback", got)
	}
	if got := pool.CooldownModelID("restricted", "auto"); got != "" {
		t.Fatalf("CooldownModelID(auto)=%q after free cooldown, want no paid fallback", got)
	}
}

// A model the catalog has not priced is not assumed free. Unknown pricing must
// keep the account filtered out rather than gamble a request on it.
func TestPickRouteKeepsExhaustedAccountFilteredWhenPricingUnknown(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:       "acc-exhausted",
		Provider: "qoder",
		Region:   "global",
		Models:   []string{"qwen3.8-flash"},
		Quota:    &QuotaSnapshot{Exceeded: true, Total: 0},
	})

	if _, ok := pool.PickRoute(RouteQuery{PublicModel: "qwen3.8-flash"}); ok {
		t.Fatal("unknown pricing: PickRoute returned the exhausted account, want none")
	}
}

// The exemption is scoped to the free model. Once the same account is asked for
// a paid model it must be filtered out again, so one free request cannot keep
// it on a paid route.
func TestPickRouteExemptionDoesNotLeakToPaidModels(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc-exhausted",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"free-one", "paid-one"},
		FreeModels: []string{"free-one"},
		Quota:      &QuotaSnapshot{Exceeded: true},
	})

	for i := 0; i < 3; i++ {
		if _, ok := pool.PickRoute(RouteQuery{PublicModel: "free-one"}); !ok {
			t.Fatalf("free-one attempt %d: no account", i)
		}
		if _, ok := pool.PickRoute(RouteQuery{PublicModel: "paid-one"}); ok {
			t.Fatalf("paid-one attempt %d: exhausted account leaked onto the paid route", i)
		}
	}
}

// RemoveModel must drop the id from the free list too, or a model the account
// stopped serving would keep exempting it from quota filtering.
func TestRemoveModelDropsFreeModelEntry(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"free-one", "other"},
		FreeModels: []string{"free-one", "other"},
	})
	pool.RemoveModel("acc", "free-one")
	item, ok := pool.ByID("acc")
	if !ok {
		t.Fatal("account missing from pool")
	}
	for _, model := range item.FreeModels {
		if CanonicalModelID(model) == CanonicalModelID("free-one") {
			t.Fatalf("removed model still in FreeModels: %v", item.FreeModels)
		}
	}
	if len(item.FreeModels) != 1 {
		t.Fatalf("FreeModels = %v, want only the surviving entry", item.FreeModels)
	}
}

// A runtime Upsert — process registration, refresh, restart — carries no
// pricing, so FreeModels must survive it the same way Models does. Losing the
// free list would drop an exhausted account off its free-model routes until the
// next catalog refresh, and that is a route which works and costs no credits.
func TestUpsertKeepsFreeModelsWhenPricingUnsupplied(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"free-one", "other"},
		FreeModels: []string{"free-one"},
		Quota:      &QuotaSnapshot{Exceeded: true, Total: 0},
	})

	pool.Upsert(Item{ID: "acc", Provider: "qoder", Region: "global"})

	item, ok := pool.ByID("acc")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if len(item.FreeModels) != 1 || CanonicalModelID(item.FreeModels[0]) != CanonicalModelID("free-one") {
		t.Fatalf("FreeModels = %v after Upsert, want [free-one]", item.FreeModels)
	}
	if len(item.Models) != 2 {
		t.Fatalf("Models = %v after Upsert, want the two cached entries", item.Models)
	}
	if _, ok := pool.PickRoute(RouteQuery{PublicModel: "free-one"}); !ok {
		t.Fatal("free model: PickRoute returned no account after Upsert, want the exhausted one")
	}
	if _, ok := pool.PickRoute(RouteQuery{PublicModel: "other"}); ok {
		t.Fatal("paid model: PickRoute returned the exhausted account, want none")
	}
}

// An explicit free list still overrides the carried-forward one, so a catalog
// refresh that reprices a model drops the stale entry instead of merging it.
func TestUpsertReplacesFreeModelsWhenSupplied(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID:         "acc",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"was-free", "now-free"},
		FreeModels: []string{"was-free"},
	})

	pool.Upsert(Item{
		ID:         "acc",
		Provider:   "qoder",
		Region:     "global",
		Models:     []string{"was-free", "now-free"},
		FreeModels: []string{"now-free"},
	})

	item, ok := pool.ByID("acc")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if len(item.FreeModels) != 1 || CanonicalModelID(item.FreeModels[0]) != CanonicalModelID("now-free") {
		t.Fatalf("FreeModels = %v, want [now-free]", item.FreeModels)
	}
}
