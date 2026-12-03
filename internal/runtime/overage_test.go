package runtime

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestApplyOverageSnapshotKeepsExhaustedPlanSelectable(t *testing.T) {
	quota := &accounts.QuotaSnapshot{
		Used: 100, Total: 100, Remaining: 0, Percentage: 100, Exceeded: true, Unit: "credits",
		Windows: []accounts.QuotaWindow{{
			ID: "credits", Used: 100, Total: 100, Remaining: 0, Percentage: 100, Exceeded: true, Unit: "credits",
		}},
	}
	applyOverageSnapshot(quota, providers.OverageSnapshot{
		Status: "ENABLED", Capability: "OVERAGE_CAPABLE", Cap: 50, Rate: 0.04, Current: 12,
	})
	if quota.Exceeded || quota.Remaining != 38 || quota.Total != 50 {
		t.Fatalf("routing totals = used %v total %v remaining %v exceeded %v", quota.Used, quota.Total, quota.Remaining, quota.Exceeded)
	}
	if quota.OverageStatus != "ENABLED" || quota.OverageCap != 50 || quota.OverageCurrent != 12 {
		t.Fatalf("switch = %+v", quota)
	}
	var overage *accounts.QuotaWindow
	for i := range quota.Windows {
		if quota.Windows[i].ID == "overage" {
			overage = &quota.Windows[i]
		}
	}
	if overage == nil || overage.Used != 12 || overage.Total != 50 || overage.Exceeded {
		t.Fatalf("window = %+v", quota.Windows)
	}
}

func TestApplyOverageSnapshotDisableRestoresPlanCredits(t *testing.T) {
	quota := &accounts.QuotaSnapshot{
		Used: 12, Total: 50, Remaining: 38, Unit: "credits",
		Windows: []accounts.QuotaWindow{
			{ID: "credits", Used: 100, Total: 100, Remaining: 0, Percentage: 100, Exceeded: true, Unit: "credits"},
			{ID: "overage", Used: 12, Total: 50, Remaining: 38, Unit: "credits"},
		},
	}
	applyOverageSnapshot(quota, providers.OverageSnapshot{Status: "DISABLED", Cap: 50, Current: 12})
	if !quota.Exceeded || quota.Total != 100 || quota.Remaining != 0 {
		t.Fatalf("plan credits not restored: %+v", quota)
	}
	for _, window := range quota.Windows {
		if window.ID == "overage" {
			t.Fatalf("overage window still present: %+v", quota.Windows)
		}
	}
}
