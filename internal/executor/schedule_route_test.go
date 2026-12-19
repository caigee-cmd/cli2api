package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func closedDailyWindow(now time.Time) (start, end string) {
	if now.Hour() >= 12 {
		return "01:00", "02:00"
	}
	return "14:00", "15:00"
}

func TestPickRouteRespectsAvailableWindow(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	now := time.Now()
	start, end := closedDailyWindow(now)
	if accounts.ScheduleAvailableAt(accounts.AvailabilitySchedule{Start: start, End: end}, now) {
		t.Fatalf("fixture window %s-%s must be closed at %v", start, end, now)
	}
	p.Upsert(Item{
		ID: "night", Provider: "qoder", Ready: ready, Models: []string{"m"},
		AvailableStart: start, AvailableEnd: end, MaxInFlight: 4,
	})
	p.Upsert(Item{
		ID: "always", Provider: "qoder", Ready: ready, Models: []string{"m"},
		MaxInFlight: 4,
	})
	picked, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || picked.ID != "always" {
		t.Fatalf("want always-on account, got %+v ok=%v", picked, ok)
	}
}

func TestPickRouteScheduleHintWhenAllClosed(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	now := time.Now()
	start, end := closedDailyWindow(now)
	p.Upsert(Item{
		ID: "closed", Provider: "qoder", Ready: ready, Models: []string{"m"},
		AvailableStart: start, AvailableEnd: end, MaxInFlight: 4,
	})
	picked, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok {
		t.Fatal("want schedule retry hint")
	}
	if picked.ID != "closed" {
		t.Fatalf("hint = %+v", picked)
	}
	after := p.RetryAfter(picked, "m")
	if after <= 0 {
		t.Fatalf("RetryAfter must point at next open, got %v", after)
	}
}

func TestCountsAndSnapshotExcludeClosedSchedule(t *testing.T) {
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	now := time.Now()
	start, end := closedDailyWindow(now)
	p.Upsert(Item{
		ID: "closed", Provider: "qoder", Ready: ready, Models: []string{"m"},
		AvailableStart: start, AvailableEnd: end, MaxInFlight: 4,
	})
	p.Upsert(Item{
		ID: "open", Provider: "qoder", Ready: ready, Models: []string{"m"},
		MaxInFlight: 4,
	})
	counts := p.Counts()
	if counts.Ready != 1 {
		t.Fatalf("ready count = %d, want 1 (closed window excluded)", counts.Ready)
	}
	snap := p.Snapshot()
	byID := map[string]bool{}
	for _, row := range snap {
		id, _ := row["id"].(string)
		readyFlag, _ := row["ready"].(bool)
		byID[id] = readyFlag
	}
	if byID["closed"] {
		t.Fatal("snapshot ready must be false outside the availability window")
	}
	if !byID["open"] {
		t.Fatal("always-on account must stay ready in snapshot")
	}
}

func TestGatewayTimeoutDoesNotCoolSeat(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true), Models: []string{"m"}})
	classified := ClassifyError(providers.ErrFirstByteTimeout)
	if classified.Cooldown != 0 || !classified.Failover {
		t.Fatalf("gateway timeout must failover without cool: %+v", classified)
	}
	p.MarkClassified("a", classified)
	item, _ := p.ByID("a")
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) > 0 {
		t.Fatalf("seat must stay open, got down=%v model=%v", item.DownUntil, item.ModelDownUntil)
	}
}
