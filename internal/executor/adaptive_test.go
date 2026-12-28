package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestNormalizeRoutingStrategyAdaptive(t *testing.T) {
	if got := NormalizeRoutingStrategy(RoutingStrategyAdaptive); got != RoutingStrategyAdaptive {
		t.Fatalf("normalize adaptive = %q", got)
	}
	canonical, ok := accounts.ParseRoutingStrategyInput("adaptive")
	if !ok || canonical != RoutingStrategyAdaptive {
		t.Fatalf("parse adaptive = %q ok=%v", canonical, ok)
	}
	found := false
	for _, s := range accounts.CanonicalRoutingStrategies() {
		if s == RoutingStrategyAdaptive {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("CanonicalRoutingStrategies must include adaptive")
	}
}

func TestAdaptiveQuotaBoostUsesFreshExpiringCredits(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	item := Item{
		ID: "expiring", Provider: "workbuddy", Models: []string{"paid"},
		Quota: &accounts.QuotaSnapshot{
			Remaining: 100, Total: 100, FetchedAt: now.Format(time.RFC3339),
			Packages: []accounts.QuotaPackage{{Remain: 100, Scope: accounts.QuotaPackageScopeAccountFEFO, EndsAt: now.Add(24 * time.Hour).Unix()}},
		},
	}
	q := RouteQuery{PublicModel: "paid"}
	if got := adaptiveQuotaBoost(item, q, now); got <= 0 {
		t.Fatalf("near-expiry positive credits must boost adaptive weight, got %v", got)
	}
	item.Quota.FetchedAt = now.Add(-2 * adaptiveQuotaFreshness).Format(time.RFC3339)
	if got := adaptiveQuotaBoost(item, q, now); got != 0 {
		t.Fatalf("stale quota must not boost adaptive weight, got %v", got)
	}
	item.Quota.FetchedAt = now.Format(time.RFC3339)
	item.Quota.Packages[0].EndsAt = now.Add(adaptiveQuotaHorizon + time.Hour).Unix()
	if got := adaptiveQuotaBoost(item, q, now); got != 0 {
		t.Fatalf("credits outside the urgency horizon must not boost, got %v", got)
	}
}

func TestAdaptiveQuotaBoostIgnoresUnknownOrFreeCredits(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	q := RouteQuery{PublicModel: "paid"}
	if got := adaptiveQuotaBoost(Item{ID: "unknown", Provider: "workbuddy"}, q, now); got != 0 {
		t.Fatalf("unknown quota must not boost, got %v", got)
	}
	item := Item{
		ID: "free", Provider: "workbuddy", FreeModels: []string{"paid"},
		Quota: &accounts.QuotaSnapshot{
			Remaining: 100, Total: 100, FetchedAt: now.Format(time.RFC3339),
			Packages: []accounts.QuotaPackage{{Remain: 100, Scope: accounts.QuotaPackageScopeAccountFEFO, EndsAt: now.Add(time.Hour).Unix()}},
		},
	}
	if got := adaptiveQuotaBoost(item, q, now); got != 0 {
		t.Fatalf("free models must not create credit urgency, got %v", got)
	}
}

func TestPickAdaptivePrefersHealthyOverFlaky(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "healthy", Provider: "qoder", Ready: ready, Weight: 1, MaxInFlight: 4, Models: []string{"m"}})
	p.Upsert(Item{ID: "flaky", Provider: "qoder", Ready: ready, Weight: 1, MaxInFlight: 4, Models: []string{"m"}})

	p.mu.Lock()
	p.ensureAdaptiveLocked()
	p.adaptive[adaptiveKey("flaky", "m")] = &adaptiveSample{errorEMA: 0.95, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("healthy", "m")] = &adaptiveSample{errorEMA: 0.02, samples: 20, updatedAt: time.Now()}
	p.mu.Unlock()

	counts := map[string]int{}
	for i := 0; i < 200; i++ {
		picked, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
		if !ok {
			t.Fatal("PickRoute returned no account")
		}
		counts[picked.ID]++
	}
	if counts["healthy"] < counts["flaky"]*2 {
		t.Fatalf("adaptive should prefer healthy, got counts=%v", counts)
	}
}

func TestAdaptiveModelScopeDoesNotCrossDemote(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: ready, Weight: 1, MaxInFlight: 4, Models: []string{"glm", "deepseek"}})
	p.Upsert(Item{ID: "b", Provider: "qoder", Ready: ready, Weight: 1, MaxInFlight: 4, Models: []string{"glm", "deepseek"}})

	// a is terrible only on glm; b is clean. deepseek on a must stay competitive.
	p.mu.Lock()
	p.ensureAdaptiveLocked()
	p.adaptive[adaptiveKey("a", "glm")] = &adaptiveSample{errorEMA: 0.95, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("a", "deepseek")] = &adaptiveSample{errorEMA: 0.02, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("b", "glm")] = &adaptiveSample{errorEMA: 0.02, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("b", "deepseek")] = &adaptiveSample{errorEMA: 0.02, samples: 20, updatedAt: time.Now()}
	p.mu.Unlock()

	glmCounts := map[string]int{}
	for i := 0; i < 200; i++ {
		picked, ok := p.PickRoute(RouteQuery{PublicModel: "glm"})
		if !ok {
			t.Fatal("glm pick failed")
		}
		glmCounts[picked.ID]++
	}
	if glmCounts["b"] < glmCounts["a"]*2 {
		t.Fatalf("glm should prefer b over flaky-a, got %v", glmCounts)
	}

	deepCounts := map[string]int{}
	for i := 0; i < 200; i++ {
		picked, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek"})
		if !ok {
			t.Fatal("deepseek pick failed")
		}
		deepCounts[picked.ID]++
	}
	// a must still get a meaningful share on deepseek (not demoted by glm).
	if deepCounts["a"] < 40 {
		t.Fatalf("deepseek on a should stay healthy, got %v", deepCounts)
	}
}

func TestMarkOKAndClassifiedUpdateAdaptive(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true), Models: []string{"m"}})

	p.MarkClassified("a", Classified{Kind: KindUnavailable, Model: "m", Cooldown: time.Second, Failover: true, Message: "boom"})
	p.mu.Lock()
	fail := p.adaptive[adaptiveKey("a", "m")]
	if fail == nil || fail.errorEMA <= 0 {
		p.mu.Unlock()
		t.Fatalf("failure must raise error EMA, got %+v", fail)
	}
	beforeError := fail.errorEMA
	p.mu.Unlock()

	p.MarkOK("a", "m")
	p.ObserveAdaptiveLatency("a", "m", 120)
	p.mu.Lock()
	okSample := p.adaptive[adaptiveKey("a", "m")]
	afterError := 0.0
	latency := 0.0
	if okSample != nil {
		afterError = okSample.errorEMA
		latency = okSample.latencyEMA
	}
	p.mu.Unlock()
	if okSample == nil || afterError >= beforeError {
		t.Fatalf("success must lower error EMA, before=%v after=%v", beforeError, afterError)
	}
	if latency < 100 || latency > 140 {
		t.Fatalf("TTFB must land near 120ms, got %v", latency)
	}
}

func TestMarkClassifiedInvalidRequestSkipsAdaptive(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true), Models: []string{"m"}})
	p.MarkClassified("a", Classified{Kind: KindInvalidRequest, Model: "m", Message: "bad request", Failover: false})
	p.mu.Lock()
	sample := p.adaptive[adaptiveKey("a", "m")]
	p.mu.Unlock()
	if sample != nil && sample.errorEMA > 0 {
		t.Fatalf("invalid request must not demote adaptive seat, got %+v", sample)
	}
}

func TestAggregationAdaptiveAccepted(t *testing.T) {
	got, err := accounts.PrepareCreateAggregation(accounts.CreateAggregation{
		ID: "logic", Name: "Logic", Strategy: accounts.AggregationAdaptive,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "glm-5.2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Strategy != accounts.AggregationAdaptive {
		t.Fatalf("strategy = %q", got.Strategy)
	}
}
