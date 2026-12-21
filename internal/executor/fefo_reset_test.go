package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestFEFOResetCandidateIdxUsesSoonestResetOnlyForEqualKnownRemaining(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	item := func(id string, remaining float64, reset time.Time) Item {
		windowReset := reset.Format(time.RFC3339)
		return Item{ID: id, Provider: "devin", Models: []string{"m"}, Quota: &QuotaSnapshot{
			Remaining: remaining, FetchedAt: now.Format(time.RFC3339),
			Windows: []accounts.QuotaWindow{{ID: "weekly", Remaining: remaining, ResetAt: windowReset}},
		}}
	}

	items := []Item{item("b", 10, now.Add(5*time.Hour)), item("a", 10, now.Add(2*time.Hour))}
	got := fefoResetCandidateIdx(items, []int{0, 1}, now)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("equal remaining reset tie-break = %v, want [1]", got)
	}

	items[1].Quota.Windows[0].ResetAt = ""
	if got := fefoResetCandidateIdx(items, []int{0, 1}, now); len(got) != 2 {
		t.Fatalf("missing reset must keep both candidates: %v", got)
	}

	items[1].Quota.Windows[0].ResetAt = now.Add(5 * time.Hour).Format(time.RFC3339)
	items[1].Quota.Remaining = 20
	if got := fefoResetCandidateIdx(items, []int{0, 1}, now); len(got) != 2 {
		t.Fatalf("different remaining must keep both candidates: %v", got)
	}
}

func TestCandidateCarriesFEFORemainingAndReset(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	item := Item{ID: "a", Provider: "devin", Models: []string{"m"}, Quota: &QuotaSnapshot{
		Remaining: 12.5, FetchedAt: now.Format(time.RFC3339),
		Windows: []accounts.QuotaWindow{{ResetAt: now.Add(3 * time.Hour).Format(time.RFC3339)}},
	}}
	got := candidateFromItem(item, RouteQuery{PublicModel: "m"}, now)
	if !got.FEFORemainingKnown || got.FEFORemaining != 12.5 || got.FEFOResetAt != now.Add(3*time.Hour).Unix() {
		t.Fatalf("FEFO quota fields = %+v", got)
	}
}
func TestFEFOResetTieBreakRoutesThroughPool(t *testing.T) {
	now := time.Now().UTC()
	ready := true
	quota := func(remaining float64, reset time.Time) *QuotaSnapshot {
		return &QuotaSnapshot{
			Remaining: remaining, FetchedAt: now.Format(time.RFC3339),
			Windows: []accounts.QuotaWindow{{ID: "weekly", Remaining: remaining, ResetAt: reset.Format(time.RFC3339)}},
		}
	}
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyFEFO)
	p.Upsert(Item{ID: "b", Provider: "devin", Ready: &ready, Models: []string{"m"}, Quota: quota(10, now.Add(5*time.Hour))})
	p.Upsert(Item{ID: "a", Provider: "devin", Ready: &ready, Models: []string{"m"}, Quota: quota(10, now.Add(2*time.Hour))})
	got, ok := p.PickRoute(RouteQuery{PublicModel: "m", ProviderFilter: "devin"})
	if !ok || got.ID != "a" {
		t.Fatalf("pool reset tie-break got=%+v ok=%v, want a", got, ok)
	}
}
