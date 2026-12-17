package executor

import (
	"testing"
	"time"
)

func TestRouteWallClockBlocksFailover(t *testing.T) {
	loop := routeLoop{
		attempts:   5,
		index:      1,
		deadline:   time.Now().Add(-time.Millisecond),
		kindBudget: NewKindBudget(DefaultRetryPolicy()),
	}
	if loop.canFailover(Classified{Kind: KindUnavailable, Failover: true}) {
		t.Fatal("expired wall clock must block failover")
	}
}

func TestRouteWallClockBudgetBounds(t *testing.T) {
	e := ChatExecutor{StreamFirstByte: 90 * time.Second}
	got := e.routeWallClockBudget()
	if got != 270*time.Second {
		t.Fatalf("3×90s = %v, want 270s", got)
	}
	e.StreamFirstByte = 10 * time.Second
	if got = e.routeWallClockBudget(); got != 2*time.Minute {
		t.Fatalf("floor = %v, want 2m", got)
	}
	e.StreamFirstByte = 3 * time.Minute
	if got = e.routeWallClockBudget(); got != 5*time.Minute {
		t.Fatalf("cap = %v, want 5m", got)
	}
}

func TestDefaultRetryPolicyCapsTimeoutHops(t *testing.T) {
	policy := DefaultRetryPolicy()
	if policy.Timeout != 4 {
		t.Fatalf("Timeout budget = %d, want 4", policy.Timeout)
	}
	if policy.Unavailable != 8 {
		t.Fatalf("Unavailable budget = %d, want 8", policy.Unavailable)
	}
	budget := NewKindBudget(policy)
	for i := 0; i < 4; i++ {
		if !budget.Consume("first_byte_timeout") {
			t.Fatalf("timeout hop %d should consume", i)
		}
	}
	if budget.Consume("first_byte_timeout") {
		t.Fatal("5th timeout hop must be refused")
	}
}

func TestPersonalCircuitSoftOpensRateLimit(t *testing.T) {
	p := NewPool(nil, nil)
	p.SetCircuitPolicy(PersonalCircuitPolicy())
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true)})

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ := p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; ok && time.Now().Before(until) {
		t.Fatalf("first rate_limit must soft-open, got until=%v", until)
	}

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ = p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; !ok || !time.Now().Before(until) {
		t.Fatalf("second rate_limit must cool, got %v", item.ModelDownUntil)
	}
}

func TestApplyCooldownJitterSpreads(t *testing.T) {
	base := 80 * time.Second
	seen := map[time.Duration]bool{}
	for i := 0; i < 40; i++ {
		got := applyCooldownJitter(base)
		if got < 70*time.Second || got > 90*time.Second {
			t.Fatalf("jitter out of ±12.5%% band: %v", got)
		}
		seen[got] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected spread of jitter values, got %v", seen)
	}
}
