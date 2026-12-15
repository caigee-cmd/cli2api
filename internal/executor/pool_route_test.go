package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestAutoModelUsesConcreteModelWhenAccountCannotAutoSelect(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "c1", Provider: "codearts", Models: []string{"GLM-5.2"}})
	p.Upsert(Item{ID: "w1", Provider: "workbuddy", Models: []string{"auto"}})
	p.Upsert(Item{ID: "unknown", Provider: "workbuddy"})

	// auto remains a wildcard route: a client may use it to let routing pick any
	// account, but dispatch must not forward the literal to an adapter that
	// requires a concrete catalog model.
	q := RouteQuery{PublicModel: "auto"}
	if got := p.LenRoute(q); got != 3 {
		t.Fatalf("auto candidates = %d, want 3", got)
	}
	if got := AccountModelID(Item{ID: "c1", Models: []string{"GLM-5.2"}}, "auto"); got != "GLM-5.2" {
		t.Fatalf("codearts auto rewrite = %q", got)
	}
	if got := AccountModelID(Item{ID: "w1", Models: []string{"auto"}}, "auto"); got != "auto" {
		t.Fatalf("workbuddy auto rewrite = %q", got)
	}
	if got := AccountModelID(Item{ID: "unknown"}, "auto"); got != "auto" {
		t.Fatalf("unknown-catalog auto rewrite = %q", got)
	}
}

func TestPickRouteRespectsProviderFamilyAndCooldown(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", URL: "http://q1", Provider: "qoder", Runtime: "child_process"})
	p.Upsert(Item{ID: "q2", URL: "http://q2", Provider: "qoder", Runtime: "child_process"})
	p.Upsert(Item{ID: "w1", Provider: "workbuddy", Runtime: "in_process"})
	p.Upsert(Item{ID: "w2", Provider: "workbuddy", Runtime: "in_process"})

	// Baseline failover stays inside one provider family.
	p.MarkClassified("w1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	next, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
	if !ok || next.ID != "w2" {
		t.Fatalf("workbuddy failover = %+v ok=%v", next, ok)
	}

	// A cooling Qoder account must never be selected for a workbuddy route.
	qpick, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder"})
	if !ok || qpick.Provider != "qoder" {
		t.Fatalf("qoder pick = %+v", qpick)
	}

	// Pin wins inside the filtered family.
	pin, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy", PreferAccount: "w2"})
	if !ok || pin.ID != "w2" {
		t.Fatalf("pin = %+v", pin)
	}

	// Excluded accounts shrink the candidate count, not the whole pool.
	if got := p.LenRoute(RouteQuery{ProviderFilter: "workbuddy", Excluded: map[string]struct{}{"w2": {}}}); got != 1 {
		t.Fatalf("workbuddy candidates after exclusion = %d", got)
	}
}

func TestAccountAliasRoutesToItsOwnModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"},
		ModelAliases: map[string]string{"kimi-k3": "kimi-k2.6"},
	})
	p.Upsert(Item{
		ID: "w1", Provider: "workbuddy", Models: []string{"kimi-k2.5"},
		ModelAliases: map[string]string{"kimi-k3": "kimi-k2.5"},
	})
	p.Upsert(Item{ID: "plain", Provider: "qoder", Models: []string{"glm-5.2"}})

	first, ok := p.PickRoute(RouteQuery{PublicModel: "kimi-k3"})
	if !ok || (first.ID != "q1" && first.ID != "w1") {
		t.Fatalf("alias pick = %+v ok=%v", first, ok)
	}
	if got := AccountModelID(first, "kimi-k3"); got == "kimi-k3" || got == "" {
		t.Fatalf("rewrite = %q", got)
	}
	if NativeModelID(first, AccountModelID(first, "kimi-k3")) == "kimi-k3" {
		t.Fatal("native id stayed on the alias")
	}
	if _, ok := p.PickRoute(RouteQuery{PublicModel: "kimi-k3", Excluded: map[string]struct{}{first.ID: {}}}); !ok {
		t.Fatal("second account with the same alias was not a candidate")
	}
	if _, ok := p.PickRoute(RouteQuery{PublicModel: "kimi-k3", PreferAccount: "plain"}); ok {
		t.Fatal("account without the alias was selected")
	}
}

// The same client-facing alias can resolve to a different real model per
// provider. A bare cross-provider route must rotate across those providers;
// the region latch is only for a single-provider regional pool.
func TestAccountAliasCrossProviderDoesNotLatchRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "q1", Provider: "qoder", Region: "global",
		Models:       []string{"glm-5.2-native"},
		ModelAliases: map[string]string{"glm-5.2": "glm-5.2-native"},
	})
	p.Upsert(Item{
		ID: "w1", Provider: "workbuddy", Region: "cn",
		Models:       []string{"glm-5.2-intl"},
		ModelAliases: map[string]string{"glm-5.2": "glm-5.2-intl"},
	})
	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.2"})
		if !ok {
			t.Fatal("no alias route")
		}
		counts[item.Provider]++
	}
	if counts["qoder"] == 0 || counts["workbuddy"] == 0 {
		t.Fatalf("alias route latched one provider: %v", counts)
	}
}

// A bare model served by several provider families is one route, not a
// single-provider regional pool. Round-robin must reach every provider even
// though the accounts sit in different regions.
func TestCrossProviderRoundRobinDoesNotLatchRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"shared"}})
	p.Upsert(Item{ID: "q2", Provider: "qoder", Region: "global", Models: []string{"shared"}})
	p.Upsert(Item{ID: "w1", Provider: "workbuddy", Region: "cn", Models: []string{"shared"}})
	p.Upsert(Item{ID: "w2", Provider: "workbuddy", Region: "cn", Models: []string{"shared"}})
	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(RouteQuery{PublicModel: "shared"})
		if !ok {
			t.Fatal("no cross-provider route")
		}
		counts[itemProvider(item)]++
	}
	if counts["qoder"] == 0 || counts["workbuddy"] == 0 {
		t.Fatalf("round-robin latched one provider: %v", counts)
	}
}

// Aliases are one-way: the key is the client-facing request name and the
// value is the real model on this account. Mapping A to B means "a request
// for A is served by real model B"; it does not rename A, and a request for
// B still reaches the account's real B (or another account that really has B).
// A dangling alias must not turn a valid native id into "model not found".
func TestDanglingAliasFallsBackToNativeModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "a1", Provider: "qoder",
		Models:           []string{"native-real"},
		ModelsRestricted: true,
		EnabledModels:    []string{"native-real"},
		ModelAliases:     map[string]string{"native-real": "missing-target"},
	})
	item, ok := p.PickRoute(RouteQuery{PublicModel: "native-real"})
	if !ok || item.ID != "a1" {
		t.Fatalf("native model must stay routable when its alias target is missing: %+v ok=%v", item, ok)
	}
	if got := AccountModelID(item, "native-real"); got != "native-real" {
		t.Fatalf("dangling alias rewrite = %q, want the native id", got)
	}
	// The alias itself still cannot invent a model the account does not have.
	if _, ok := p.PickRoute(RouteQuery{PublicModel: "missing-target"}); ok {
		t.Fatal("a dangling alias must not create a ghost route")
	}
}

func TestAccountAliasDirectionIsPublicToReal(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "a1", Provider: "qoder",
		Models:       []string{"model-a", "model-b"},
		ModelAliases: map[string]string{"model-a": "model-b"},
	})

	item, ok := p.PickRoute(RouteQuery{PublicModel: "model-a"})
	if !ok || item.ID != "a1" {
		t.Fatalf("alias A pick = %+v ok=%v", item, ok)
	}
	if got := AccountModelID(item, "model-a"); got != "model-b" {
		t.Fatalf("alias A rewrite = %q want model-b", got)
	}

	item, ok = p.PickRoute(RouteQuery{PublicModel: "model-b"})
	if !ok || item.ID != "a1" {
		t.Fatalf("real B pick = %+v ok=%v", item, ok)
	}
	if got := AccountModelID(item, "model-b"); got != "model-b" {
		t.Fatalf("real B rewrite = %q want model-b (alias must not apply in reverse)", got)
	}
}

// To expose real model A under the client-facing name B, the alias must be
// B -> A. That is also the direction cross-provider aggregation relies on:
// one public name, a different real model per provider.
func TestAccountAliasCrossProviderAggregationUsesPublicToReal(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "q1", Provider: "qoder", Region: "global",
		Models:       []string{"model-a"},
		ModelAliases: map[string]string{"model-b": "model-a"},
	})
	p.Upsert(Item{
		ID: "w1", Provider: "workbuddy", Region: "cn",
		Models: []string{"model-b"},
	})

	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(RouteQuery{PublicModel: "model-b"})
		if !ok {
			t.Fatal("no cross-provider aggregation route")
		}
		counts[item.ID]++
	}
	if counts["q1"] == 0 || counts["w1"] == 0 {
		t.Fatalf("public model-b did not aggregate both providers: %v", counts)
	}

	q1, _ := p.ByID("q1")
	w1, _ := p.ByID("w1")
	if got := AccountModelID(q1, "model-b"); got != "model-a" {
		t.Fatalf("q1 rewrite = %q want model-a", got)
	}
	if got := AccountModelID(w1, "model-b"); got != "model-b" {
		t.Fatalf("w1 rewrite = %q want model-b", got)
	}
}

// The inverse configuration (A -> B) cannot put real A behind a request for
// B. B only reaches accounts that really serve B; this is the footgun the
// operator sees as "requesting B returns B, not A".
func TestAccountAliasInverseDirectionDoesNotAggregate(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "q1", Provider: "qoder", Region: "global",
		Models:       []string{"model-a"},
		ModelAliases: map[string]string{"model-a": "model-b"},
	})
	p.Upsert(Item{
		ID: "w1", Provider: "workbuddy", Region: "cn",
		Models: []string{"model-b"},
	})

	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, ok := p.PickRoute(RouteQuery{PublicModel: "model-b"})
		if !ok {
			t.Fatal("real model-b route missing")
		}
		counts[item.ID]++
	}
	if counts["q1"] != 0 || counts["w1"] != 10 {
		t.Fatalf("inverse alias unexpectedly reached q1: %v", counts)
	}
}

// A logical aggregation member is a public model name. Per-account aliases
// must still rewrite it after the member is picked, so one logical model can
// bind qoder's real model-a and workbuddy's real model-b.
func TestAggregateMemberHonorsAccountAliasAfterPick(t *testing.T) {
	plan := aggPlan(
		accounts.AggregationMember{Provider: "qoder", Model: "model-b", Priority: 0},
		accounts.AggregationMember{Provider: "workbuddy", Model: "model-b", Priority: 1},
	)
	loop := routeLoop{resolver: plan.resolver()}
	q1 := Item{
		ID: "q1", Provider: "qoder", Models: []string{"model-a"},
		ModelAliases: map[string]string{"model-b": "model-a"},
	}
	w1 := Item{
		ID: "w1", Provider: "workbuddy", Models: []string{"model-b"},
	}

	if member, ok := plan.matchMember(q1); !ok || member.Model != "model-b" {
		t.Fatalf("q1 aggregate member = %+v ok=%v, want model-b", member, ok)
	}
	if member, ok := plan.matchMember(w1); !ok || member.Model != "model-b" {
		t.Fatalf("w1 aggregate member = %+v ok=%v, want model-b", member, ok)
	}

	for _, tc := range []struct {
		item Item
		want string
	}{
		{q1, "model-a"},
		{w1, "model-b"},
	} {
		req := translate.ChatRequest{Model: "logical-model-b"}
		got := sanitizeForItem(tc.item, loop.dispatchRequest(tc.item, req))
		if got.Model != tc.want {
			t.Fatalf("%s aggregate model = %q want %q", tc.item.ID, got.Model, tc.want)
		}
	}
}

func TestRestrictedAccountOnlyServesEnabledModels(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "limited", Provider: "qoder", Models: []string{"glm-5.2", "kimi-k2.6"},
		EnabledModels: []string{"glm-5.2"}, ModelsRestricted: true,
	})
	if _, ok := p.PickRoute(RouteQuery{PublicModel: "kimi-k2.6"}); ok {
		t.Fatal("disabled model was routed")
	}
	got, ok := p.PickRoute(RouteQuery{PublicModel: "glm-5.2"})
	if !ok || got.ID != "limited" {
		t.Fatalf("enabled model = %+v ok=%v", got, ok)
	}
}

// Unchecking an alias target in the available-model list must not take the
// alias itself offline. A direct request for that target stays rejected.
func TestAliasStaysRoutableWhenTargetIsUnchecked(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{
		ID: "wb", Provider: "workbuddy", Region: "global",
		Models: []string{"deepseek-v4.1-flash-intl", "deepseek-v4.1-flash"},
		ModelAliases: map[string]string{
			"deepseek-v4.1-flash-intl": "deepseek-v4.1-flash",
		},
		EnabledModels:    []string{"deepseek-v4.1-flash-intl"},
		ModelsRestricted: true,
	})

	got, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4.1-flash-intl"})
	if !ok || got.ID != "wb" {
		t.Fatalf("alias pick = %+v ok=%v", got, ok)
	}
	if rewritten := AccountModelID(got, "deepseek-v4.1-flash-intl"); rewritten != "deepseek-v4.1-flash" {
		t.Fatalf("alias rewrite = %q", rewritten)
	}
	if _, ok := p.PickRoute(RouteQuery{PublicModel: "deepseek-v4.1-flash"}); ok {
		t.Fatal("unchecked target was routed directly")
	}
}

func TestNormalizeProviderRegionAndAllowlist(t *testing.T) {
	if got := NormalizeProviderFamily(""); got != "qoder" {
		t.Fatalf("empty provider = %q", got)
	}
	if got := NormalizeRegion(""); got != "global" {
		t.Fatalf("empty region = %q", got)
	}
	if !ProviderAllowed("", []string{"qoder"}) {
		t.Fatal("empty account provider must match a qoder allowlist")
	}
	if ProviderAllowed("trae", []string{"qoder"}) {
		t.Fatal("trae must not match a qoder allowlist")
	}
	if !ProviderAllowed("workbuddy", nil) {
		t.Fatal("empty allowlist must admit every family")
	}
	if !ProviderAllowed("Qoder", []string{"qoder"}) || !ProviderAllowed("qoder", []string{"QODER"}) {
		t.Fatal("provider allowlists must match case-insensitively")
	}

	ready := Item{ID: "a", Models: []string{"hy3"}, ProvenModels: []string{"glm-5.2"}}
	if !ItemHasModel(ready, "glm-5.2") {
		t.Fatal("proven models must satisfy ItemHasModel")
	}
	if ItemHasModel(Item{ID: "b", Models: []string{"hy3"}}, "glm-5.2") {
		t.Fatal("catalog without the model must fail ItemHasModel")
	}
	coolingUnknown := Item{ID: "c", DownUntil: time.Now().Add(time.Hour)}
	if ItemHasModel(coolingUnknown, "glm-5.2") {
		t.Fatal("cooling empty catalog must fail ItemHasModel")
	}
	if !ItemCouldServeModel(coolingUnknown, "glm-5.2") {
		t.Fatal("cooling empty catalog must still belong on the model route")
	}
}

func TestPickRouteNormalizesProviderAndRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", URL: "http://q1", Runtime: "child_process"})
	p.Upsert(Item{ID: "q2", URL: "http://q2", Provider: "Qoder", Region: "Global", Runtime: "child_process"})
	p.Upsert(Item{ID: "w1", Provider: "WorkBuddy", Region: "CN", Runtime: "in_process"})

	qoder, ok := p.PickRoute(RouteQuery{ProviderFilter: "QODER", PreferAccount: "q1"})
	if !ok || qoder.ID != "q1" {
		t.Fatalf("empty provider must match qoder filter, got %+v ok=%v", qoder, ok)
	}
	global, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "GLOBAL", PreferAccount: "q1"})
	if !ok || global.ID != "q1" {
		t.Fatalf("empty region must match global filter, got %+v ok=%v", global, ok)
	}
	workbuddy, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy", RegionFilter: "cn"})
	if !ok || workbuddy.ID != "w1" {
		t.Fatalf("mixed-case provider/region = %+v ok=%v", workbuddy, ok)
	}
	stored, ok := p.ByID("w1")
	if !ok || stored.Provider != "workbuddy" || stored.Region != "cn" {
		t.Fatalf("upsert must store canonical provider/region, got %+v", stored)
	}
	empty, ok := p.ByID("q1")
	if !ok || empty.Provider != "qoder" || empty.Region != "global" {
		t.Fatalf("empty provider/region must store qoder/global, got %+v", empty)
	}
}

func TestPickRouteCandidateCountShrinksAfterRegionPin(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "g1", URL: "http://g1", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.Upsert(Item{ID: "g2", URL: "http://g2", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.Upsert(Item{ID: "c1", URL: "http://c1", Provider: "qoder", Region: "cn", Runtime: "child_process"})

	open := RouteQuery{ProviderFilter: "qoder"}
	if n := p.LenRoute(open); n != 3 {
		t.Fatalf("unpinned qoder candidates = %d", n)
	}
	first, ok := p.PickRoute(open)
	if !ok || first.ID != "g1" {
		t.Fatalf("first pick = %+v ok=%v", first, ok)
	}

	pinned := RouteQuery{ProviderFilter: "qoder", RegionFilter: first.Region, Excluded: map[string]struct{}{first.ID: {}}}
	if n := p.LenRoute(pinned); n != 1 {
		t.Fatalf("after first failure, same-region candidates = %d, want 1", n)
	}
	if n := p.LenRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "cn"}); n != 1 {
		t.Fatalf("cn candidates must stay out of the pinned retry set, got %d", n)
	}
	retry, ok := p.PickRoute(pinned)
	if !ok || retry.ID != "g2" {
		t.Fatalf("retry pick = %+v ok=%v", retry, ok)
	}
}

func TestPickRouteBarePrefixMatchesGlobalOnlyPool(t *testing.T) {
	// A bare "qoder/model" request carries no region pin, so a pool with only
	// international (global) accounts must still route; only an explicit -cn/
	// pin may exclude them.
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "g1", URL: "http://g1", Provider: "qoder", Region: "global", Runtime: "child_process"})

	got, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder"})
	if !ok || got.ID != "g1" {
		t.Fatalf("bare qoder prefix must route to the global-only account, got %+v ok=%v", got, ok)
	}
	if n := p.LenRoute(RouteQuery{ProviderFilter: "qoder"}); n != 1 {
		t.Fatalf("unpinned qoder candidates = %d, want 1", n)
	}
	if _, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "cn"}); ok {
		t.Fatal("an explicit -cn/ pin must not match a global-only pool")
	}
}

func TestPickRouteHonorsAPIKeyAllowlist(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "q1", URL: "http://q1", Provider: "qoder", Runtime: "child_process"})
	p.Upsert(Item{ID: "w1", Provider: "workbuddy", Runtime: "in_process"})
	p.Upsert(Item{ID: "t1", Provider: "trae", Runtime: "in_process"})

	got, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"trae"}})
	if !ok || got.ID != "t1" {
		t.Fatalf("allowlist pick = %+v ok=%v", got, ok)
	}
	if n := p.LenRoute(RouteQuery{AllowedProviders: []string{"qoder", "workbuddy"}}); n != 2 {
		t.Fatalf("two-family allowlist count = %d", n)
	}
	if _, ok := p.PickRoute(RouteQuery{ProviderFilter: "trae", AllowedProviders: []string{"qoder"}}); ok {
		t.Fatal("key limited to qoder must not pick trae")
	}
}

func TestPickRouteKeepsQoderFailoverInsideRegion(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "g1", URL: "http://g1", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.Upsert(Item{ID: "g2", URL: "http://g2", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.Upsert(Item{ID: "c1", URL: "http://c1", Provider: "qoder", Region: "cn", Runtime: "child_process"})

	p.MarkClassified("g1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	next, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "global"})
	if !ok || next.ID != "g2" {
		t.Fatalf("global failover = %+v ok=%v", next, ok)
	}

	cn, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "cn"})
	if !ok || cn.ID != "c1" {
		t.Fatalf("cn pick = %+v ok=%v", cn, ok)
	}

	p.MarkClassified("c1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	escaped, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "cn", PreferAccount: "c1"})
	if !ok || escaped.Region == "global" {
		t.Fatalf("cooling CN pin escaped to %+v ok=%v", escaped, ok)
	}
	if got := p.LenRoute(RouteQuery{ProviderFilter: "qoder", RegionFilter: "global"}); got != 2 {
		t.Fatalf("global candidates = %d", got)
	}
}

func TestMergeModelsKeepsNativeSpelling(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "t1", Provider: "trae", Runtime: "in_process"})
	p.MergeModels("t1", []string{"DeepSeek-V4-Flash", "deepseek-v4-flash", "glm-5.2"})
	item, ok := p.ByID("t1")
	if !ok || len(item.Models) != 2 || item.Models[0] != "DeepSeek-V4-Flash" {
		t.Fatalf("models=%v", item.Models)
	}
	if NativeModelID(item, "deepseek-v4-flash") != "DeepSeek-V4-Flash" {
		t.Fatalf("native=%q", NativeModelID(item, "deepseek-v4-flash"))
	}
}

func TestPickRouteFiltersByPublicModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", URL: "http://a", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.Upsert(Item{ID: "b", URL: "http://b", Provider: "qoder", Region: "global", Runtime: "child_process"})
	p.MergeModels("a", []string{"glm-5.2"})
	p.MergeModels("b", []string{"hy3", "glm-5.2"})

	got, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", PublicModel: "hy3"})
	if !ok || got.ID != "b" {
		t.Fatalf("hy3 pick = %+v ok=%v", got, ok)
	}
	if n := p.LenRoute(RouteQuery{ProviderFilter: "qoder", PublicModel: "hy3"}); n != 1 {
		t.Fatalf("hy3 candidates = %d", n)
	}

	if _, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", PublicModel: "hy3", PreferAccount: "a"}); ok {
		t.Fatal("pin to an account that does not serve hy3 must not silently switch")
	}

	unknown, ok := p.PickRoute(RouteQuery{ProviderFilter: "qoder", PublicModel: "hy3", PreferAccount: "missing"})
	if !ok || unknown.ID != "b" {
		t.Fatalf("unknown pin should fall back to hy3 account, got %+v ok=%v", unknown, ok)
	}
}

func TestModelNotAvailableDoesNotCooldown(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", URL: "http://a", Provider: "qoder"})
	p.MarkClassified("a", Classified{Kind: KindModelNotAvailable, Failover: true, Cooldown: 15 * time.Second, Message: "hy3 missing"})
	item, ok := p.ByID("a")
	if !ok || !item.DownUntil.IsZero() || item.LastKind != "" {
		t.Fatalf("model_not_available must not cool the account: %+v", item)
	}
}

func TestQuotaUsesLongCooldownWithoutRotation(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "w1", Provider: "workbuddy"})
	p.Upsert(Item{ID: "w2", Provider: "workbuddy"})
	p.MarkClassified("w1", Classified{Kind: KindQuota, Cooldown: 0, Message: "insufficient credit", Failover: false})
	item, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
	if !ok || item.ID != "w1" {
		t.Fatalf("quota should not remove the account from rotation: %+v", item)
	}
}

func TestPickRouteRegionScopedAllowlist(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "wc1", Provider: "workbuddy", Region: "cn", Runtime: "in_process"})
	p.Upsert(Item{ID: "wg1", Provider: "workbuddy", Region: "global", Runtime: "in_process"})
	p.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Runtime: "child_process"})

	// A cn-only key picks the cn account and never the global one.
	for i := 0; i < 10; i++ {
		got, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn"}})
		if !ok || got.ID != "wc1" {
			t.Fatalf("cn-only pick = %+v ok=%v, want wc1", got, ok)
		}
	}

	// LenRoute counts only granted candidates.
	if n := p.LenRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn"}}); n != 1 {
		t.Fatalf("cn-only LenRoute = %d, want 1", n)
	}
	if n := p.LenRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn", "workbuddy:global"}}); n != 2 {
		t.Fatalf("cn+global LenRoute = %d, want 2", n)
	}

	// Pin to an out-of-grant account falls back to scheduling inside the
	// grant, never to the pinned account.
	got, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn"}, PreferAccount: "wg1"})
	if !ok || got.ID != "wc1" {
		t.Fatalf("pin outside grant = %+v ok=%v, want wc1", got, ok)
	}

	// The legacy bare family entry keeps admitting every region.
	for _, region := range []string{"cn", "global"} {
		got, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"workbuddy"}, RegionFilter: region})
		if !ok || got.Region != region {
			t.Fatalf("bare grant region %s pick = %+v ok=%v", region, got, ok)
		}
	}

	// Family filter plus a region-scoped grant never crosses regions.
	if _, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy", RegionFilter: "global", AllowedProviders: []string{"workbuddy:cn"}}); ok {
		t.Fatal("cn-only key must not pick a global account even with an explicit region filter")
	}

	// A key granted qoder only never sees workbuddy accounts regardless of region.
	if _, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"qoder:global"}, ProviderFilter: "workbuddy"}); ok {
		t.Fatal("qoder-only key must not pick workbuddy")
	}
}

func TestPickRouteRegionScopedFailoverStaysInsideGrant(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "wc1", Provider: "workbuddy", Region: "cn", Runtime: "in_process"})
	p.Upsert(Item{ID: "wc2", Provider: "workbuddy", Region: "cn", Runtime: "in_process"})
	p.Upsert(Item{ID: "wg1", Provider: "workbuddy", Region: "global", Runtime: "in_process"})

	// Failover after a cn account 429 must land on the other cn account,
	// never on the global one.
	p.MarkClassified("wc1", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true})
	got, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn"}, Excluded: map[string]struct{}{"wc1": {}}})
	if !ok || got.ID != "wc2" {
		t.Fatalf("failover inside grant = %+v ok=%v, want wc2", got, ok)
	}

	// With every cn account excluded, the global account must not surface.
	if _, ok := p.PickRoute(RouteQuery{AllowedProviders: []string{"workbuddy:cn"}, Excluded: map[string]struct{}{"wc1": {}, "wc2": {}}}); ok {
		t.Fatal("exhausted cn grant must not fall through to global")
	}
}

// A route latches onto one region so a balanced pool does not flip between
// regions as rotation advances. The latch must not survive a bulk change in
// pool composition: landing many accounts of another region on the route has
// to re-seat it, otherwise the new accounts never receive any traffic.
func TestPickRouteReseatsStaleRegionLatch(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "g1", URL: "http://g1", Provider: "workbuddy", Region: "global", Runtime: "in_process"})
	p.Upsert(Item{ID: "g2", URL: "http://g2", Provider: "workbuddy", Region: "global", Runtime: "in_process"})

	for i := 0; i < 5; i++ {
		got, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
		if !ok || got.Region != "global" {
			t.Fatalf("cold route pick %d = %+v ok=%v, want global", i, got, ok)
		}
	}

	// A migration lands many CN accounts on the same route.
	for i := 0; i < 10; i++ {
		id := "c" + itoa(i)
		p.Upsert(Item{ID: id, URL: "http://" + id, Provider: "workbuddy", Region: "cn", Runtime: "in_process"})
	}

	seen := map[string]int{}
	for i := 0; i < 12; i++ {
		got, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
		if !ok {
			t.Fatalf("pick %d after migration failed", i)
		}
		seen[got.Region]++
	}
	if seen["cn"] == 0 {
		t.Fatalf("stale global latch starved the new cn accounts: %v", seen)
	}
	if seen["global"] != 0 {
		t.Fatalf("route must re-seat fully on the largest region: %v", seen)
	}
}

// The hysteresis must not re-seat a roughly balanced pool, or the route would
// thrash between two comparable regions.
func TestPickRouteKeepsRegionLatchWhenBalanced(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "g1", URL: "http://g1", Provider: "workbuddy", Region: "global", Runtime: "in_process"})
	p.Upsert(Item{ID: "c1", URL: "http://c1", Provider: "workbuddy", Region: "cn", Runtime: "in_process"})

	first, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
	if !ok {
		t.Fatal("first pick failed")
	}
	for i := 0; i < 8; i++ {
		got, ok := p.PickRoute(RouteQuery{ProviderFilter: "workbuddy"})
		if !ok || got.Region != first.Region {
			t.Fatalf("balanced pool flipped region: first=%s pick %d = %+v ok=%v", first.Region, i, got, ok)
		}
	}
}
