package executor

import (
	"testing"
	"time"
)

func TestDecideAccountVsModelScope(t *testing.T) {
	auth := Decide(Classified{Kind: KindAuth, Failover: true, Cooldown: time.Minute, Model: "glm"}, true, 1)
	if auth.Scope != CoolScopeAccount || !auth.Cool || auth.Action != ActionRetry {
		t.Fatalf("auth decision=%+v", auth)
	}
	rate := Decide(Classified{Kind: KindRateLimit, Failover: true, Cooldown: time.Minute, Model: "glm"}, true, 2)
	if rate.Scope != CoolScopeModel || rate.Action != ActionRetry {
		t.Fatalf("rate_limit decision=%+v", rate)
	}
	terminal := Decide(Classified{Kind: KindRateLimit, Failover: true, Cooldown: time.Minute, Model: "glm"}, false, 2)
	if terminal.Action != ActionTerminal {
		t.Fatalf("no peer must terminate, got %+v", terminal)
	}
	exhausted := Decide(Classified{Kind: KindRateLimit, Failover: true, Cooldown: time.Minute, Model: "glm"}, true, 0)
	if exhausted.Action != ActionTerminal {
		t.Fatalf("kind budget exhausted must terminate, got %+v", exhausted)
	}
	nameless := Decide(Classified{Kind: KindRateLimit, Failover: true, Cooldown: time.Minute}, true, 2)
	if nameless.Scope != CoolScopeNone || nameless.Cool {
		t.Fatalf("nameless rate_limit must not cool, got %+v", nameless)
	}
}

func TestKindBudgetConsumesPerKind(t *testing.T) {
	b := NewKindBudget(RetryPolicy{RateLimit: 2, Unavailable: 1, Default: 1})
	if !b.Consume(KindRateLimit) {
		t.Fatal("first rate_limit hop must be allowed")
	}
	if !b.Consume(KindRateLimit) {
		t.Fatal("second rate_limit hop must be allowed")
	}
	if b.Consume(KindRateLimit) {
		t.Fatal("third rate_limit hop must be refused")
	}
	if !b.Consume(KindUnavailable) {
		t.Fatal("unavailable uses its own budget")
	}
	if b.Consume(KindUnavailable) {
		t.Fatal("second unavailable hop must be refused")
	}
}

func TestCircuitSoftOpenRateLimit(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true)})
	p.SetCircuitPolicy(CircuitPolicy{RateLimit: 1, Window: time.Minute})

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ := p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; ok && time.Now().Before(until) {
		t.Fatalf("first rate_limit must not open model circuit, got until=%v", until)
	}

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ = p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; !ok || !time.Now().Before(until) {
		t.Fatalf("second rate_limit must open model circuit, got %v", item.ModelDownUntil)
	}
	if !item.DownUntil.IsZero() {
		t.Fatalf("model circuit must not park the whole account: down=%v", item.DownUntil)
	}
}

func TestCircuitHardRateLimitOpensImmediately(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true)})
	p.SetCircuitPolicy(PersonalCircuitPolicy())

	p.MarkClassified("a", Classified{
		Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour,
		Failover: true, Hard: true, Message: "explicit reset",
	})
	item, _ := p.ByID("a")
	until, ok := item.ModelDownUntil["glm"]
	if !ok || !time.Now().Before(until) {
		t.Fatalf("hard rate_limit must open model circuit on first failure, got %v", item.ModelDownUntil)
	}
	if !item.DownUntil.IsZero() {
		t.Fatalf("hard model rate_limit must not park the whole account: down=%v", item.DownUntil)
	}
}

func TestCircuitAuthOpensImmediately(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true)})
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: time.Minute, Failover: true, Message: "401"})
	item, _ := p.ByID("a")
	if item.DownUntil.IsZero() || time.Now().After(item.DownUntil) {
		t.Fatalf("auth must open account circuit immediately, down=%v", item.DownUntil)
	}
}

func TestPickLeastBusy(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyLeastBusy)
	p.Upsert(Item{ID: "busy", Provider: "qoder", Ready: ready, InFlight: 2, MaxInFlight: 4, Models: []string{"m"}})
	p.Upsert(Item{ID: "idle", Provider: "qoder", Ready: ready, InFlight: 0, MaxInFlight: 4, Models: []string{"m"}})
	picked, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || picked.ID != "idle" {
		t.Fatalf("least-busy picked=%+v ok=%v", picked, ok)
	}
}

func boolPtr(v bool) *bool { return &v }
