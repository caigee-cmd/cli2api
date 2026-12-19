package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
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

func TestCanFailoverUsesTimeoutCodeBudgetNotUnavailable(t *testing.T) {
	loop := routeLoop{
		attempts:   10,
		index:      1,
		kindBudget: NewKindBudget(DefaultRetryPolicy()),
	}
	classified := ClassifyError(providers.ErrFirstByteTimeout)
	if classified.Kind != KindUnavailable || classified.Code != "first_byte_timeout" {
		t.Fatalf("ClassifyError first-byte = %+v, want kind=unavailable code=first_byte_timeout", classified)
	}
	for i := 0; i < 4; i++ {
		if !loop.canFailover(classified) {
			t.Fatalf("timeout hop %d should still failover", i)
		}
	}
	if loop.canFailover(classified) {
		t.Fatal("5th first-byte timeout hop must be refused by Timeout=4")
	}
	// Ordinary unavailable (no timeout code) still uses Unavailable=8.
	plain := Classified{Kind: KindUnavailable, Failover: true}
	loop.kindBudget = NewKindBudget(DefaultRetryPolicy())
	for i := 0; i < 8; i++ {
		if !loop.canFailover(plain) {
			t.Fatalf("unavailable hop %d should still failover", i)
		}
	}
	if loop.canFailover(plain) {
		t.Fatal("9th plain unavailable hop must be refused")
	}
}

func TestBudgetKeyPrefersTimeoutCodes(t *testing.T) {
	if got := budgetKey(Classified{Kind: KindUnavailable, Code: "stream_idle_timeout"}); got != "stream_idle_timeout" {
		t.Fatalf("budgetKey idle = %q", got)
	}
	if got := budgetKey(Classified{Kind: KindUnavailable, Code: "nonstream_timeout"}); got != "nonstream_timeout" {
		t.Fatalf("budgetKey nonstream = %q", got)
	}
	if got := budgetKey(Classified{Kind: KindUnavailable}); got != KindUnavailable {
		t.Fatalf("budgetKey plain unavailable = %q", got)
	}
	policy := DefaultRetryPolicy()
	if policy.budgetFor("stream_idle_timeout") != policy.Timeout {
		t.Fatal("stream_idle_timeout must hit Timeout budget")
	}
	// Legacy "stream_idle" without _timeout must not steal the Timeout lane;
	// the Contains("timeout") fallback also does not match.
	if policy.budgetFor("stream_idle") != policy.Default {
		t.Fatalf("stream_idle budget = %d, want Default=%d", policy.budgetFor("stream_idle"), policy.Default)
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
