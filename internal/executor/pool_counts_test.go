package executor

import (
	"testing"
	"time"
)

func TestPoolCountsReadyHotCoolingInFlight(t *testing.T) {
	ready := true
	hot := true
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: &ready, Hot: &hot, InFlight: 2})
	p.Upsert(Item{ID: "b", Provider: "qoder", Ready: &ready, InFlight: 1})
	p.MarkClassified("b", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true, Model: "m"})

	counts := p.Counts()
	if counts.Items != 2 || counts.Ready != 2 || counts.Hot != 1 || counts.InFlight != 3 {
		t.Fatalf("counts=%+v", counts)
	}
	if counts.Cooling != 0 {
		// model-scoped cool must not count as account cooling
		t.Fatalf("model cool must not inflate account cooling, got %+v", counts)
	}
	p.MarkClassified("a", Classified{Kind: KindAuth, Cooldown: time.Hour, Message: "401", Failover: true})
	counts = p.Counts()
	if counts.Cooling != 1 {
		t.Fatalf("account cool missing: %+v", counts)
	}
}
