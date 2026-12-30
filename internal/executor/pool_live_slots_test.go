package executor

import (
	"testing"
	"time"
)

func TestPoolLiveSlotsOccupancyAndModelCool(t *testing.T) {
	ready := true
	p := NewPool(nil, nil)
	since := time.Now().Add(-2 * time.Second)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: &ready, InFlight: 2, InFlightSince: since})
	p.MarkClassified("a", Classified{Kind: KindRateLimit, Cooldown: time.Hour, Message: "429", Failover: true, Model: "m1"})

	slots := p.LiveSlots()
	slot, ok := slots["a"]
	if !ok {
		t.Fatal("missing live slot")
	}
	if slot.InFlight != 2 {
		t.Fatalf("inflight=%d", slot.InFlight)
	}
	if slot.InFlightSince.IsZero() {
		t.Fatal("expected in_flight_since")
	}
	if slot.DownUntil.IsZero() == false {
		t.Fatal("model cool must not set account DownUntil")
	}
	if until, ok := slot.ModelDownUntil["m1"]; !ok || until.IsZero() {
		t.Fatalf("model cool missing: %+v", slot.ModelDownUntil)
	}
}

func TestPoolUpsertPreservesLiveOccupancy(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", MaxInFlight: 2})
	if !p.Acquire("a") {
		t.Fatal("acquire failed")
	}
	before := p.LiveSlots()["a"]
	p.Upsert(Item{ID: "a", MaxInFlight: 1})
	after := p.LiveSlots()["a"]
	if before.InFlightSince.IsZero() || after.InFlight != 1 || after.InFlightSince != before.InFlightSince {
		t.Fatalf("upsert changed live occupancy: before %+v, after %+v", before, after)
	}
	p.Release("a")
	idle := p.LiveSlots()["a"]
	if idle.InFlight != 0 || !idle.InFlightSince.IsZero() {
		t.Fatalf("release did not clear live occupancy: %+v", idle)
	}
}
