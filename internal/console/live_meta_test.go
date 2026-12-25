package console

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestBuildLiveSnapshotFromMetaJoinsPoolSlots(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	metas := []accounts.LiveAccountMeta{
		{ID: "a1", Name: "Alpha", Provider: "qoder", Enabled: true, MaxInFlight: 4},
		{ID: "a2", Name: "Beta", Provider: "qoder", Enabled: false, MaxInFlight: 2},
	}
	slots := map[string]executor.LiveSlot{
		"a1": {
			InFlight: 1, InFlightSince: now.Add(-time.Second),
			ModelDownUntil: map[string]time.Time{"m": now.Add(time.Minute)},
			LastKind:       "rate_limit",
		},
	}
	snap := buildLiveSnapshotFromMeta(metas, slots, 3, executor.SessionAffinityStats{}, now)
	if snap.InFlight != 1 || snap.Capacity != 4 || snap.RPM != 3 {
		t.Fatalf("snap inflight/capacity/rpm=%d/%d/%d", snap.InFlight, snap.Capacity, snap.RPM)
	}
	if len(snap.Workers) != 2 {
		t.Fatalf("workers=%d", len(snap.Workers))
	}
	w0 := snap.Workers[0]
	if !w0.Busy || w0.LastErrorKind != "rate_limit" || w0.StartedAt == "" || !w0.ModelLimited {
		t.Fatalf("a1 worker=%+v", w0)
	}
	if len(snap.RateLimits) != 1 || snap.RateLimits[0].Model != "m" {
		t.Fatalf("rate_limits=%+v", snap.RateLimits)
	}
	w1 := snap.Workers[1]
	if w1.Busy || w1.InFlight != 0 || w1.ModelLimited || w1.StartedAt != "" {
		t.Fatalf("disabled idle worker must stay empty: %+v", w1)
	}
}
