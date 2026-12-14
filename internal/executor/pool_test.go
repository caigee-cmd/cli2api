package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestRoundRobinSkipsDownAccounts(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020", "http://c:3020"}, []string{"a", "b", "c"})
	first, ok := p.Pick("", nil)
	if !ok || first.ID != "a" {
		t.Fatalf("first=%+v ok=%v", first, ok)
	}
	second, ok := p.Pick("", nil)
	if !ok || second.ID != "b" {
		t.Fatalf("second=%+v ok=%v", second, ok)
	}
	p.MarkDown("c", time.Hour, "quota")
	third, ok := p.Pick("", nil)
	if !ok || third.ID != "a" {
		t.Fatalf("third after wrap should skip down c, got %+v", third)
	}
	preferred, ok := p.Pick("b", nil)
	if !ok || preferred.ID != "b" {
		t.Fatalf("prefer b got %+v", preferred)
	}
	excluded := map[string]struct{}{"a": {}, "b": {}}
	fallback, ok := p.Pick("", excluded)
	if !ok || fallback.ID != "c" {
		t.Fatalf("excluded fallback got %+v ok=%v", fallback, ok)
	}
}

func TestPickKeepsMonthlyExhaustedAccountWithResourcePackage(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MergeQuota("a", &QuotaSnapshot{
		Percentage:               100,
		Exceeded:                 false,
		HasResourcePackage:       true,
		ResourcePackageRemaining: 50,
	})

	item, ok := p.Pick("", nil)
	if !ok || item.ID != "a" {
		t.Fatalf("resource-package account should remain routable, got %+v ok=%v", item, ok)
	}
}

func TestRoundRobinSkipsNotReadyAccounts(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020", "http://c:3020"}, []string{"a", "b", "c"})
	p.MergeHealth("a", false, false, 0, 0, "account not found")

	first, ok := p.Pick("", nil)
	if !ok || first.ID != "b" {
		t.Fatalf("not-ready a should be skipped, got %+v ok=%v", first, ok)
	}

	p.MergeHealth("b", false, false, 0, 0, "worker unavailable")
	second, ok := p.Pick("", nil)
	if !ok || second.ID != "c" {
		t.Fatalf("not-ready b should be skipped, got %+v ok=%v", second, ok)
	}

	p.MergeHealth("a", true, true, 0, 0, "")
	third, ok := p.Pick("", nil)
	if !ok || third.ID != "a" {
		t.Fatalf("ready a should rejoin rotation, got %+v ok=%v", third, ok)
	}
}

func TestMergeHealthDoesNotClobberDeadRecovery(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	restartAt := time.Now().Add(time.Minute)
	p.SetRuntimeState("a", "dead", restartAt, 2, "account daemon exited")

	p.MergeHealth("a", false, false, 0, 1, "connection refused")

	item, ok := p.ByID("a")
	if !ok {
		t.Fatal("account disappeared")
	}
	if item.RuntimeState != "dead" {
		t.Fatalf("runtime state = %q, want dead", item.RuntimeState)
	}
	if item.RestartBackoffLevel != 2 {
		t.Fatalf("backoff level = %d, want 2", item.RestartBackoffLevel)
	}
	if item.NextRestartAt.IsZero() || item.NextRestartAt.Before(time.Now()) {
		t.Fatalf("next restart at = %v, want a future deadline", item.NextRestartAt)
	}
	if item.LastError != "connection refused" {
		t.Fatalf("last error = %q, want probe error kept for display", item.LastError)
	}

	p.MergeHealth("a", true, false, 0, 1, "")
	item, _ = p.ByID("a")
	if item.RuntimeState != "ready" || !item.NextRestartAt.IsZero() {
		t.Fatalf("successful health should leave recovery, got %+v", item)
	}
}

func TestUpsertKeepsExistingQuota(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MergeQuota("a", &QuotaSnapshot{Remaining: 900, Total: 1000, Unit: "credits"})
	p.MergeHealth("a", true, true, 0, 0, "")
	p.Upsert(Item{ID: "a", URL: "http://a:3020", Provider: "trae", Runtime: "in_process"})
	item, _ := p.ByID("a")
	if item.Quota == nil || item.Quota.Remaining != 900 || item.Provider != "trae" {
		t.Fatalf("quota should survive upsert, got %+v", item)
	}
	if item.Ready == nil || !*item.Ready || item.Hot == nil || !*item.Hot {
		t.Fatalf("health should survive upsert, got ready=%v hot=%v", item.Ready, item.Hot)
	}
}

func TestClearAccountQuotaCooldownLeavesModelCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindQuota, Cooldown: time.Hour, Message: "usage quota exhausted"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "swe-2", Cooldown: time.Hour, Message: "capacity"})
	p.ClearAccountQuotaCooldown("a")
	item, _ := p.ByID("a")
	if !item.DownUntil.IsZero() || item.LastKind != "" {
		t.Fatalf("account quota cooldown still set: %+v", item)
	}
	if until, ok := item.ModelDownUntil["swe-2"]; !ok || until.IsZero() {
		t.Fatalf("model cooldown must remain: %+v", item.ModelDownUntil)
	}
}

func TestMarkOKClearsCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	if item, _ := p.ByID("a"); item.DownUntil.IsZero() {
		t.Fatal("expected cooldown")
	}
	p.MarkOK("a", "")
	if item, _ := p.ByID("a"); !item.DownUntil.IsZero() || item.LastError != "" {
		t.Fatalf("expected clear, got %+v", item)
	}
}

func TestBackoffLevelIsCapped(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	for i := 0; i < backoffMaxLevel+20; i++ {
		p.MarkClassified("a", Classified{Kind: KindUnavailable, Cooldown: time.Second, Failover: true})
	}
	item, _ := p.ByID("a")
	if item.BackoffLevel != backoffMaxLevel {
		t.Fatalf("account backoff level = %d, want %d", item.BackoffLevel, backoffMaxLevel)
	}

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Second, Failover: true, Model: "glm-5.3"})
	for i := 0; i < backoffMaxLevel+20; i++ {
		p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Second, Failover: true, Model: "glm-5.3"})
	}
	item, _ = p.ByID("a")
	if item.ModelBackoff["glm-5.3"] != backoffMaxLevel {
		t.Fatalf("model backoff level = %d, want %d", item.ModelBackoff["glm-5.3"], backoffMaxLevel)
	}
}

func TestUpsertKeepsExistingModelCooldownWhenEmptyMaps(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})
	p.Upsert(Item{ID: "a", URL: "http://a:3020", ModelDownUntil: map[string]time.Time{}, ModelBackoff: map[string]int{}, ModelLastKind: map[string]string{}})
	item, _ := p.ByID("a")
	if _, ok := item.ModelDownUntil["glm-5.3"]; !ok {
		t.Fatalf("upsert cleared model cooldown: %+v", item)
	}
}

func TestPickSkipsQuotaCooldownOnlyWhenMarkedDown(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.MarkClassified("a", Classified{Kind: KindQuota, Cooldown: 0, Message: "quota", Failover: false})
	first, ok := p.Pick("", nil)
	if !ok || first.ID != "a" {
		t.Fatalf("quota should not take the account out of rotation, got %+v", first)
	}
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	next, ok := p.Pick("", nil)
	if !ok || next.ID != "b" {
		t.Fatalf("rate-limited a should be skipped, got %+v", next)
	}
}

// A numeric rotation cursor silently re-seats rotation when the candidate set
// shrinks (a retry excludes an account, or one enters cooldown), starving some
// accounts and hammering others. The cursor must resume from the previous
// pick's identity instead.
func TestRotationSurvivesShrinkingCandidateSet(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020", "http://c:3020", "http://d:3020"},
		[]string{"a", "b", "c", "d"})
	picks := map[string]int{}
	for i := 0; i < 8; i++ {
		item, ok := p.Pick("", nil)
		if !ok {
			t.Fatalf("pick %d failed", i)
		}
		picks[item.ID]++
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		if picks[id] != 2 {
			t.Fatalf("even rotation expected 2 picks each, got %v", picks)
		}
	}

	// Take b out the way a retry exclusion or cooldown would. Rotation must
	// continue from c, not restart at a.
	excluded := map[string]struct{}{"b": {}}
	got := map[string]int{}
	for i := 0; i < 6; i++ {
		item, _ := p.Pick("", excluded)
		got[item.ID]++
	}
	for _, id := range []string{"a", "c", "d"} {
		if got[id] != 2 {
			t.Fatalf("b excluded: expected 2 picks each, got %v", got)
		}
	}
	if got["b"] != 0 {
		t.Fatalf("excluded b was picked: %v", got)
	}
}

func TestMaxInFlightCapsConcurrency(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.Upsert(Item{ID: "a", MaxInFlight: 1})
	p.Upsert(Item{ID: "b", MaxInFlight: 1})
	p.MergeHealth("a", true, false, 0, 0, "")
	p.MergeHealth("b", true, false, 0, 0, "")
	if !p.Acquire("a") {
		t.Fatal("acquire a")
	}

	// a is saturated at its limit, so traffic must move to b.
	item, ok := p.Pick("", nil)
	if !ok || item.ID != "b" {
		t.Fatalf("saturated account must be skipped, got %+v", item)
	}
	// Both saturated: MaxInFlight is the sole bottleneck, so the pool must
	// decline to dispatch (ok=false) rather than round-trip into a worker
	// 429. The executor maps this to a rate-limit Retry-After.
	if !p.Acquire("b") {
		t.Fatal("acquire b")
	}
	if _, ok := p.Pick("", nil); ok {
		t.Fatal("fully saturated pool must decline to dispatch, not surface a candidate")
	}
}

func TestMaxInFlightUnsetDoesNotBlock(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MergeHealth("a", true, false, 0, 0, "")
	// Without MaxInFlight, Acquire never caps; inflate the counter freely.
	for i := 0; i < 999; i++ {
		if !p.Acquire("a") {
			t.Fatalf("acquire %d failed", i)
		}
	}
	if _, ok := p.Pick("", nil); !ok {
		t.Fatal("an unset limit must not block routing")
	}
}

func TestWeightedRotationIsProportional(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.SetRoutingStrategy(RoutingStrategyWeightedRoundRobin)
	p.Upsert(Item{ID: "a", Weight: 90})
	p.Upsert(Item{ID: "b", Weight: 10})
	counts := map[string]int{}
	for i := 0; i < 20; i++ {
		item, _ := p.Pick("", nil)
		counts[item.ID]++
	}
	if counts["a"] != 18 || counts["b"] != 2 {
		t.Fatalf("weight 90:10 over 20 picks = %v", counts)
	}
}

func TestUniformWeightsUsePlainRoundRobin(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.Upsert(Item{ID: "a", Weight: 50})
	p.Upsert(Item{ID: "b", Weight: 50})
	counts := map[string]int{}
	for i := 0; i < 8; i++ {
		item, _ := p.Pick("", nil)
		counts[item.ID]++
	}
	if counts["a"] != 4 || counts["b"] != 4 {
		t.Fatalf("uniform weights must stay even, got %v", counts)
	}
}

func TestFillFirstUsesHighestPriorityUntilUnavailable(t *testing.T) {
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyFillFirst)
	p.Upsert(Item{ID: "low", Weight: 20})
	p.Upsert(Item{ID: "high", Weight: 80})
	for i := 0; i < 4; i++ {
		item, ok := p.Pick("", nil)
		if !ok || item.ID != "high" {
			t.Fatalf("fill-first pick %d = %+v, ok=%v", i, item, ok)
		}
	}
	p.MarkDown("high", time.Hour, "busy")
	item, ok := p.Pick("", nil)
	if !ok || item.ID != "low" {
		t.Fatalf("fill-first fallback = %+v, ok=%v", item, ok)
	}
}

func TestQuotaStrategiesRankByRemainingRatio(t *testing.T) {
	newPool := func(strategy string) *Pool {
		p := NewPool(nil, nil)
		p.SetRoutingStrategy(strategy)
		p.Upsert(Item{ID: "unknown", Quota: nil})
		p.Upsert(Item{ID: "mid", Quota: &QuotaSnapshot{Remaining: 50, Total: 100}})
		p.Upsert(Item{ID: "low", Quota: &QuotaSnapshot{Remaining: 10, Total: 100}})
		p.Upsert(Item{ID: "high", Quota: &QuotaSnapshot{Percentage: 10}})
		return p
	}

	p := newPool(RoutingStrategyLeastQuotaFirst)
	if item, ok := p.Pick("", nil); !ok || item.ID != "low" {
		t.Fatalf("least quota first = %+v, ok=%v", item, ok)
	}
	excluded := map[string]struct{}{"low": {}}
	if item, ok := p.Pick("", excluded); !ok || item.ID != "mid" {
		t.Fatalf("least quota fallback = %+v, ok=%v", item, ok)
	}

	p = newPool(RoutingStrategyMostQuotaFirst)
	if item, ok := p.Pick("", nil); !ok || item.ID != "high" {
		t.Fatalf("most quota first = %+v, ok=%v", item, ok)
	}
	excluded = map[string]struct{}{"high": {}}
	if item, ok := p.Pick("", excluded); !ok || item.ID != "mid" {
		t.Fatalf("most quota fallback = %+v, ok=%v", item, ok)
	}

	p = newPool(RoutingStrategyMostQuotaFirst)
	if item, ok := p.Pick("", map[string]struct{}{"high": {}, "mid": {}}); !ok || item.ID != "low" {
		t.Fatalf("unknown quota must sort after known: %+v, ok=%v", item, ok)
	}
}

func TestModelPoolQuotaStrategyOverride(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "low", Quota: &QuotaSnapshot{Remaining: 1, Total: 100}})
	p.Upsert(Item{ID: "high", Quota: &QuotaSnapshot{Remaining: 99, Total: 100}})
	item, ok := p.PickRoute(RouteQuery{StrategyOverride: string(accounts.AggregationLeastQuotaFirst)})
	if !ok || item.ID != "low" {
		t.Fatalf("aggregation least quota override = %+v, ok=%v", item, ok)
	}
}

func TestFEFOStrategyOverrideAppliesToCandidates(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "expired",
		Quota: &QuotaSnapshot{
			Packages: []accounts.QuotaPackage{{
				Scope:  accounts.QuotaPackageScopeAccountFEFO,
				Unit:   "credits",
				Remain: 10,
				EndsAt: time.Now().Add(-time.Hour).Unix(),
			}},
		},
	})
	q := RouteQuery{PublicModel: "paid", StrategyOverride: RoutingStrategyFEFO}
	if n := p.LenRoute(q); n != 0 {
		t.Fatalf("FEFO override must exclude depleted package from candidate count, got %d", n)
	}
	if p.HasCapacity(q) {
		t.Fatal("FEFO override must exclude depleted package from capacity")
	}
	if item, ok := p.PickRoute(q); ok {
		t.Fatalf("FEFO override must exclude depleted package from selection, got %+v", item)
	}
}

func TestModelCooldownLeavesOtherModelsAvailable(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})

	item, _ := p.PickRoute(RouteQuery{PublicModel: "glm-5.3"})
	if item.ID != "a" {
		t.Fatalf("all cooling: must still surface the account, got %+v", item)
	}
	// No candidate is down for a different model, so the account serves it.
	if item, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash"}); !ok || item.ID != "a" {
		t.Fatalf("model-scoped cooldown must not block other models, got %+v ok=%v", item, ok)
	}
}

// "auto" is a real catalog model, not a wildcard. A capacity 429 on it must
// cool only the auto route; the rest of the account stays dispatchable.
func TestAutoRateLimitStaysModelScoped(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"auto", "glm-5.3"}})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "auto"})

	item, _ := p.ByID("a")
	if !item.DownUntil.IsZero() {
		t.Fatalf("auto rate limit parked the whole account until %v", item.DownUntil)
	}
	if _, ok := item.ModelDownUntil["auto"]; !ok {
		t.Fatalf("auto cooldown missing: %+v", item.ModelDownUntil)
	}
	if retry := p.RetryAfter(item, "auto"); retry <= 0 {
		t.Fatalf("auto must still carry a retry-after, got %v", retry)
	}
	if picked, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.3"}); !ok || picked.ID != "a" {
		t.Fatalf("glm-5.3 must stay routable, got %+v ok=%v", picked, ok)
	}
	if picked, ok := p.PickRoute(RouteQuery{PublicModel: "auto"}); !ok || picked.ID != "a" || p.RetryAfter(picked, "auto") <= 0 {
		t.Fatalf("auto pick must surface the cooling account as a retry hint, got %+v ok=%v", picked, ok)
	}
}

// A success on the auto route clears only auto's cooldown. It must not wipe
// the cooldown recorded for another concrete model on the same account.
func TestSuccessOnAutoKeepsOtherModelCooldown(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"auto", "glm-5.3"}})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "auto"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})

	p.MarkOK("a", "auto")

	item, _ := p.ByID("a")
	if _, ok := item.ModelDownUntil["auto"]; ok {
		t.Fatalf("auto success must clear its own cooldown: %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelDownUntil["glm-5.3"]; !ok {
		t.Fatalf("auto success must not clear glm-5.3: %+v", item.ModelDownUntil)
	}
}

// A 5xx or timeout that names a model is that model's problem. Only auth,
// quota, and readiness failures may park the whole account.
func TestModelFailureDoesNotParkTheAccount(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Models: []string{"glm-5.3", "deepseek-v4-flash"}})
	p.MarkClassified("a", Classified{Kind: KindUnavailable, Cooldown: 15 * time.Second, Failover: true, Model: "glm-5.3"})

	item, _ := p.ByID("a")
	if !item.DownUntil.IsZero() {
		t.Fatalf("a model 5xx parked the whole account until %v", item.DownUntil)
	}
	if _, ok := item.ModelDownUntil["glm-5.3"]; !ok {
		t.Fatalf("model cooldown missing: %+v", item.ModelDownUntil)
	}
	if picked, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash"}); !ok || picked.ID != "a" {
		t.Fatalf("other model must stay routable, got %+v ok=%v", picked, ok)
	}
}

func TestAccountCooldownBlocksEveryModel(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.MarkClassified("a", Classified{Kind: KindUnavailable, Cooldown: time.Hour, Failover: true})
	counts := map[string]int{}
	for i := 0; i < 4; i++ {
		item, _ := p.PickRoute(RouteQuery{PublicModel: "glm-5.3"})
		counts[item.ID]++
	}
	if counts["a"] != 0 || counts["b"] != 4 {
		t.Fatalf("account-wide cooldown must block all models, got %v", counts)
	}
}

func TestRepeatedFailuresBackOff(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	base := 30 * time.Second
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: base, Failover: true})
	first, _ := p.ByID("a")

	// Windows timers can resolve coarser than the two consecutive calls; let
	// the clock advance so the extended deadline is observable.
	time.Sleep(10 * time.Millisecond)
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: base, Failover: true})
	second, _ := p.ByID("a")
	if !second.DownUntil.After(first.DownUntil) {
		t.Fatalf("repeat failure must extend the cooldown: %v then %v", first.DownUntil, second.DownUntil)
	}
	if second.BackoffLevel < first.BackoffLevel {
		t.Fatalf("backoff level must climb: %d then %d", first.BackoffLevel, second.BackoffLevel)
	}

	// Success clears the ladder.
	p.MarkOK("a", "")
	reset, _ := p.ByID("a")
	if reset.BackoffLevel != 0 || !reset.DownUntil.IsZero() {
		t.Fatalf("MarkOK must reset backoff: %+v", reset)
	}
}

func TestBackoffIsCapped(t *testing.T) {
	for level := 0; level < 40; level++ {
		d, next := nextBackoffCooldown(time.Minute, level)
		if d > backoffCeiling {
			t.Fatalf("level %d cooldown %v exceeds ceiling %v", level, d, backoffCeiling)
		}
		if next > backoffMaxLevel && next != level {
			t.Fatalf("level %d returned next %d past the cap", level, next)
		}
	}
}

func TestNormalizeWeight(t *testing.T) {
	cases := map[int]int{0: 50, 1: 1, 50: 50, 100: 100, 101: 50, -5: 50}
	for input, want := range cases {
		if got := NormalizeWeight(input); got != want {
			t.Fatalf("NormalizeWeight(%d)=%d want %d", input, got, want)
		}
	}
}

func TestSetWeightUpdatesLiveRouting(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Weight: 10})
	p.SetWeight("a", 90)
	item, ok := p.ByID("a")
	if !ok || item.Weight != 90 {
		t.Fatalf("live weight = %+v, ok=%v", item, ok)
	}
}

// P1#1: a pinned account that is model-cooled (or saturated) must not be
// returned over the pin; the pool falls through to normal scheduling among
// the remaining eligible accounts, so the client's X-Qoder-Account can no
// longer defeat per-model cooldown or MaxInFlight.
func TestPreferAccountEscapesModelCooldown(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})
	// Pin a, which is cooled for glm-5.3; must fall through to b.
	item, ok := p.PickRoute(RouteQuery{PreferAccount: "a", PublicModel: "glm-5.3"})
	if !ok || item.ID != "b" {
		t.Fatalf("pinned+model-cooled a must escape to b, got %+v ok=%v", item, ok)
	}
}

func TestPreferAccountEscapesSaturation(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.Upsert(Item{ID: "a", MaxInFlight: 1})
	p.Upsert(Item{ID: "b", MaxInFlight: 1})
	p.MergeHealth("a", true, false, 0, 0, "")
	p.MergeHealth("b", true, false, 0, 0, "")
	if !p.Acquire("a") {
		t.Fatal("acquire a")
	}
	// Pin a, which is at its concurrency cap; must fall through to b.
	item, ok := p.PickRoute(RouteQuery{PreferAccount: "a"})
	if !ok || item.ID != "b" {
		t.Fatalf("pinned+saturated a must escape to b, got %+v ok=%v", item, ok)
	}
}

// P1#2: a model-scoped success clears only that model's cooldown and
// backoff ladder; other models keep their cooldowns. A 200 on model-B must
// not un-cool a still-rate-limited model-A.
func TestMarkOKScopedToModelLeavesOthers(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "deepseek-v4-flash"})
	// Success on deepseek-v4-flash only.
	p.MarkOK("a", "deepseek-v4-flash")
	item, _ := p.ByID("a")
	if _, ok := item.ModelDownUntil["deepseek-v4-flash"]; ok {
		t.Fatalf("deepseek-v4-flash cooldown must be cleared, got %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelDownUntil["glm-5.3"]; !ok {
		t.Fatalf("glm-5.3 cooldown must survive, got %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelBackoff["deepseek-v4-flash"]; ok {
		t.Fatalf("deepseek-v4-flash backoff must be cleared, got %+v", item.ModelBackoff)
	}
	if _, ok := item.ModelBackoff["glm-5.3"]; !ok {
		t.Fatalf("glm-5.3 backoff must survive, got %+v", item.ModelBackoff)
	}
}

// P1#3: backoff only climbs on a repeat of the same kind. A change in kind
// (rate_limit -> auth) must restart the ladder, not keep climbing.
func TestBackoffResetsOnKindChange(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	base := 30 * time.Second
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: base, Failover: true})
	first, _ := p.ByID("a")
	// Different kind with the same base cooldown: ladder restarts, so the
	// cooldown must not exceed (and should equal) the base. Wait for the
	// clock to advance so Windows' coarser timer cannot return the same
	// instant for both calls.
	time.Sleep(10 * time.Millisecond)
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: base, Failover: true})
	second, _ := p.ByID("a")
	if !second.DownUntil.After(first.DownUntil) {
		t.Fatalf("expected a fresh cooldown at base duration, first=%v second=%v", first.DownUntil, second.DownUntil)
	}
	// The new-kind cooldown must be ~base, not escalated. Allow slack for
	// the time between the two MarkClassified calls.
	got := time.Until(second.DownUntil)
	if got > base+5*time.Second {
		t.Fatalf("kind change must reset backoff, got cooldown %v > base %v", got, base)
	}
}

func TestRotationStateRemainsBoundedForLongTailModels(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.SetRoutingStrategy(RoutingStrategyWeightedRoundRobin)
	p.Upsert(Item{ID: "a", Weight: 80})
	p.Upsert(Item{ID: "b", Weight: 20})
	for i := 0; i < rotationLimit+1; i++ {
		if _, ok := p.PickRoute(RouteQuery{PublicModel: "model-" + itoa(i)}); !ok {
			t.Fatalf("pick %d failed", i)
		}
	}
	if len(p.lastPicked) > rotationLimit || len(p.lastRegion) > rotationLimit || len(p.weightCounter) > rotationLimit {
		t.Fatalf("rotation state exceeded limit: picked=%d region=%d weights=%d", len(p.lastPicked), len(p.lastRegion), len(p.weightCounter))
	}
}

// P1#4: when every eligible account is only concurrency-saturated (no
// cooldown), PickRoute must decline to dispatch (ok=false). When any
// account is cooling, it surfaces the earliest-resume candidate with
// ok=true so the caller can report a retry-after.
func TestSaturatedOnlyReturnsFalseButCoolingReturnsCandidate(t *testing.T) {
	p := NewPool([]string{"http://a:3020", "http://b:3020"}, []string{"a", "b"})
	p.Upsert(Item{ID: "a", MaxInFlight: 1})
	p.Upsert(Item{ID: "b", MaxInFlight: 1})
	p.MergeHealth("a", true, false, 0, 0, "")
	p.MergeHealth("b", true, false, 0, 0, "")
	if !p.Acquire("a") || !p.Acquire("b") {
		t.Fatal("acquire a/b")
	}
	// Pure saturation: no cooldown anywhere -> decline.
	if _, ok := p.Pick("", nil); ok {
		t.Fatal("fully saturated pool must decline to dispatch")
	}
	// Now a is cooling instead of saturated; it must be surfaced.
	p.Release("a")
	p.MarkDown("a", time.Hour, "cooling")
	item, ok := p.Pick("", nil)
	if !ok || item.ID != "a" {
		t.Fatalf("cooling account must be surfaced, got %+v ok=%v", item, ok)
	}
}

// P1#1: the observer snapshot must deep-copy the mutable reference fields
// (ModelDownUntil, ModelBackoff, ModelLastKind, Models, Quota). A struct
// copy aliases the live pool maps, so the async persistence drainer racing
// a later MarkClassified would read partially-written maps. clone() detaches
// them.
func TestItemCloneIsDeep(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Failover: true, Model: "glm-5.3"})
	var first Item
	once := 0
	p.SetObserver(func(item Item) {
		if once == 0 {
			first = item
			once = 1
		}
	})
	// Capture one snapshot with a 30m cooldown, then mutate the live item
	// with a different cooldown. The captured snapshot must keep the 30m
	// value, proving the map was deep-copied rather than aliased.
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: 30 * time.Minute, Failover: true, Model: "glm-5.3"})
	if first.ModelDownUntil == nil {
		t.Fatal("snapshot must capture the model cooldown")
	}
	snap := first.ModelDownUntil["glm-5.3"]
	// Mutating the live pool must not change the detached snapshot.
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: 15 * time.Minute, Failover: true, Model: "glm-5.3"})
	if !first.ModelDownUntil["glm-5.3"].Equal(snap) {
		t.Fatalf("clone must deep-copy ModelDownUntil: snapshot changed after live mutation to %v (was %v)",
			first.ModelDownUntil["glm-5.3"], snap)
	}
}

// P2#3: per-model last-kind prevents cross-model backoff confusion. The
// account-level failures (auth, quota, readiness) must share one backoff
// ladder even when callers accidentally attach a model.
func TestAccountBackoffIgnoresModelForAccountFailures(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	base := 30 * time.Second
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: base, Failover: true, Model: "glm-5.3"})
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: base, Failover: true, Model: "deepseek-v4-flash"})
	item, _ := p.ByID("a")
	if item.DownUntil.IsZero() {
		t.Fatal("account failure must set account cooldown")
	}
	if len(item.ModelDownUntil) != 1 {
		t.Fatalf("only the model failure should be model-scoped, got %+v", item.ModelDownUntil)
	}
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: base, Failover: true, Model: "glm-5.3"})
	item, _ = p.ByID("a")
	if item.BackoffLevel != 1 {
		t.Fatalf("repeated account auth should climb account backoff, got %d", item.BackoffLevel)
	}
	if _, ok := item.ModelBackoff["deepseek-v4-flash"]; ok {
		t.Fatalf("account auth must not create a model backoff: %+v", item.ModelBackoff)
	}
	if _, ok := item.ModelLastKind["deepseek-v4-flash"]; ok {
		t.Fatalf("account auth must not create a model kind: %+v", item.ModelLastKind)
	}
}

func TestQuotaCooledEmptyCatalogDoesNotBlockProvenAccount(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "quota", Provider: "workbuddy", Region: "cn"})
	p.Upsert(Item{ID: "ready", Provider: "workbuddy", Region: "cn"})
	p.MarkClassified("quota", Classified{Kind: KindQuota, Cooldown: time.Hour, Message: "额度已用尽"})
	p.MarkOK("ready", "deepseek-v4-flash")
	p.MergeModels("ready", []string{"glm-5.2"})

	item, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash", ProviderFilter: "workbuddy"})
	if !ok || item.ID != "ready" {
		t.Fatalf("proven ready account must win over quota-cooled empty catalog, got %+v ok=%v", item, ok)
	}
	if retry := p.RetryAfter(item, "deepseek-v4-flash"); retry > 0 {
		t.Fatalf("ready account must be dispatchable, retry-after=%v", retry)
	}
}

func TestQuotaCooledEmptyCatalogSurfacesQuotaHint(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "quota", Provider: "workbuddy", Region: "cn"})
	p.MarkClassified("quota", Classified{Kind: KindQuota, Cooldown: time.Hour, Message: "额度已用尽"})

	item, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4-flash", ProviderFilter: "workbuddy"})
	if !ok || item.ID != "quota" {
		t.Fatalf("quota-cooled empty catalog must surface as a retry hint, got %+v ok=%v", item, ok)
	}
	if retry := p.RetryAfter(item, "deepseek-v4-flash"); retry <= 0 {
		t.Fatal("quota hint must carry retry-after")
	}
	if p.LenRoute(RouteQuery{PublicModel: "deepseek-v4-flash", ProviderFilter: "workbuddy"}) != 0 {
		t.Fatal("quota-cooled empty catalog must not count as a live candidate")
	}
}

func TestNormalizeModelNameStripsProviderPrefix(t *testing.T) {
	for input, want := range map[string]string{
		"DeepSeek: DeepSeek V4.1 Flash": "deepseek-v4.1-flash",
		"DeepSeek_V4.1_Flash":           "deepseek-v4.1-flash",
		"workbuddy/deepseek-v4.1-flash": "workbuddy/deepseek-v4.1-flash",
		"MiniMax-M3":                    "minimax-m3",
		"Qwen3.7-Plus":                  "qwen3.7-plus",
	} {
		if got := NormalizeModelName(input); got != want {
			t.Fatalf("NormalizeModelName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAcquireReleaseCapsAndFloors(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.Upsert(Item{ID: "a", MaxInFlight: 2})
	if !p.Acquire("a") || !p.Acquire("a") {
		t.Fatal("first two acquires must succeed")
	}
	if p.Acquire("a") {
		t.Fatal("third acquire must fail at MaxInFlight")
	}
	item, _ := p.ByID("a")
	if item.InFlight != 2 {
		t.Fatalf("in_flight=%d want 2", item.InFlight)
	}
	if item.InFlightSince.IsZero() {
		t.Fatal("InFlightSince must be set while busy")
	}
	since := item.InFlightSince
	p.Release("a")
	item, _ = p.ByID("a")
	if item.InFlight != 1 {
		t.Fatalf("after release in_flight=%d want 1", item.InFlight)
	}
	if !item.InFlightSince.Equal(since) {
		t.Fatal("InFlightSince must stay on the first 0→1 while still busy")
	}
	p.Release("a")
	p.Release("a") // floor at zero
	item, _ = p.ByID("a")
	if item.InFlight != 0 {
		t.Fatalf("over-release in_flight=%d want 0", item.InFlight)
	}
	if !item.InFlightSince.IsZero() {
		t.Fatal("InFlightSince must clear when idle")
	}
	if p.Acquire("missing") {
		t.Fatal("unknown id must not acquire")
	}
	p.Release("missing") // no-op
}

func TestMergeHealthDoesNotOverwriteInFlight(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.Upsert(Item{ID: "a", MaxInFlight: 4})
	if !p.Acquire("a") || !p.Acquire("a") {
		t.Fatal("acquire")
	}
	p.MergeHealth("a", true, true, 0, 3, "")
	item, _ := p.ByID("a")
	if item.InFlight != 2 {
		t.Fatalf("MergeHealth must not clobber InFlight, got %d", item.InFlight)
	}
	if item.Hot == nil || !*item.Hot || item.Restarts != 3 {
		t.Fatalf("health fields should update, got %+v", item)
	}
}

func TestUpsertPreservesInFlight(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	if !p.Acquire("a") {
		t.Fatal("acquire")
	}
	p.Upsert(Item{ID: "a", URL: "http://a:3021", Provider: "qoder", MaxInFlight: 4})
	item, _ := p.ByID("a")
	if item.InFlight != 1 {
		t.Fatalf("Upsert must keep InFlight, got %d", item.InFlight)
	}
}

func TestStatusOnlyQuotaMatchesNilForTheCreditFloor(t *testing.T) {
	query := RouteQuery{creditFloorDefault: 1}
	nilQuota := Item{Provider: "kiro"}
	statusOnly := Item{Provider: "kiro", Quota: &accounts.QuotaSnapshot{OverageStatus: "ENABLED"}}
	zeroCredits := Item{Provider: "kiro", Quota: &accounts.QuotaSnapshot{Unit: "credits"}}
	if routeQuotaExceeded(nilQuota, query) != routeQuotaExceeded(statusOnly, query) {
		t.Fatal("a snapshot with no unit and no totals must route like a nil quota")
	}
	if !routeQuotaExceeded(zeroCredits, query) {
		t.Fatal("a zero credit balance must still hit the credit floor")
	}
	if _, known := quotaRemainingRatio(statusOnly); known {
		t.Fatal("status-only quota must stay unknown for quota sorting")
	}
}

func TestQuotaRemainingRatioTreatsZeroSnapshotAsUnknown(t *testing.T) {
	if _, known := quotaRemainingRatio(Item{Quota: &accounts.QuotaSnapshot{}}); known {
		t.Fatal("empty quota snapshot must be unknown, not 100% remaining")
	}
	if ratio, known := quotaRemainingRatio(Item{Quota: &accounts.QuotaSnapshot{Percentage: 40}}); !known || ratio != 0.6 {
		t.Fatalf("percentage-only ratio = %v known=%v, want 0.6/true", ratio, known)
	}
	if ratio, known := quotaRemainingRatio(Item{Quota: &accounts.QuotaSnapshot{Total: 10, Remaining: 3}}); !known || ratio != 0.3 {
		t.Fatalf("total/remaining ratio = %v known=%v, want 0.3/true", ratio, known)
	}
}

func TestPickQuotaStrategySortsUnknownQuotaLast(t *testing.T) {
	unknown := Item{ID: "unknown", Quota: &accounts.QuotaSnapshot{}}
	known := Item{ID: "known", Quota: &accounts.QuotaSnapshot{Total: 10, Remaining: 5}}
	if picked := pickQuotaStrategy([]Item{unknown, known}, true, ""); picked.ID != "known" {
		t.Fatalf("most-quota-first picked %q, want known (unknown quota sorts last)", picked.ID)
	}
	if picked := pickQuotaStrategy([]Item{unknown, known}, false, ""); picked.ID != "known" {
		t.Fatalf("least-quota-first picked %q, want known (unknown quota sorts last)", picked.ID)
	}
}

// Equal or unknown quotas must still rotate; otherwise least-quota-first pins
// the route to the lowest ID and an exhausted account is retried forever.
func TestPickQuotaStrategyRotatesTies(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a1", Provider: "qoder", Models: []string{"shared"}})
	p.Upsert(Item{ID: "a2", Provider: "qoder", Models: []string{"shared"}})
	p.SetRoutingStrategy(RoutingStrategyLeastQuotaFirst)
	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(RouteQuery{PublicModel: "shared"})
		if !ok {
			t.Fatal("no route")
		}
		counts[item.ID]++
	}
	if counts["a1"] == 0 || counts["a2"] == 0 {
		t.Fatalf("quota strategy pinned one account: %v", counts)
	}
}

func TestClearCooldownWithoutModelClearsEverything(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	var versions []uint64
	p.SetObserver(func(item Item) { versions = append(versions, item.StateVersion) })
	p.MarkClassified("a", Classified{Kind: KindQuota, Cooldown: time.Hour, Message: "quota"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "swe-2", Cooldown: time.Hour, Message: "capacity"})
	if !p.ClearCooldown("a", "") {
		t.Fatal("ClearCooldown reported missing account")
	}
	item, _ := p.ByID("a")
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 || len(item.ModelBackoff) != 0 || len(item.ModelLastKind) != 0 {
		t.Fatalf("cooldown state not cleared: %+v", item)
	}
	if item.LastError != "" || item.LastKind != "" || item.BackoffLevel != 0 {
		t.Fatalf("failure state not cleared: %+v", item)
	}
	if len(versions) < 3 || versions[len(versions)-1] <= versions[len(versions)-2] {
		t.Fatalf("StateVersion must advance on clear, got %v", versions)
	}
}

func TestClearCooldownOneModelKeepsOthers(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "swe-2", Cooldown: time.Hour, Message: "capacity"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm-5", Cooldown: time.Hour, Message: "capacity"})
	p.ClearCooldown("a", "swe-2")
	item, _ := p.ByID("a")
	if _, ok := item.ModelDownUntil["swe-2"]; ok {
		t.Fatalf("swe-2 cooldown should be gone: %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelDownUntil["glm-5"]; !ok {
		t.Fatalf("glm-5 cooldown must remain: %+v", item.ModelDownUntil)
	}
	if item.LastError == "" {
		t.Fatal("LastError must stay while another model is still cooling")
	}
	p.ClearCooldown("a", "glm-5")
	item, _ = p.ByID("a")
	if item.LastError != "" || item.LastKind != "" || len(item.ModelDownUntil) != 0 {
		t.Fatalf("last model cleared, failure state should reset: %+v", item)
	}
}

func TestClearCooldownDoesNotRememberProvenModel(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "swe-2", Cooldown: time.Hour, Message: "capacity"})
	p.ClearCooldown("a", "swe-2")
	item, _ := p.ByID("a")
	if len(item.ProvenModels) != 0 {
		t.Fatalf("manual clear must not mark a model proven: %v", item.ProvenModels)
	}
}

func TestClearCooldownUnknownAccount(t *testing.T) {
	p := NewPool([]string{"http://a:3020"}, []string{"a"})
	if p.ClearCooldown("missing", "") {
		t.Fatal("unknown account must report false")
	}
}
