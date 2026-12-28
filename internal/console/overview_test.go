package console

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestBuildOverviewAccountsUsesMetaAndConsoleSlots(t *testing.T) {
	ready := true
	hot := true
	until := time.Now().UTC().Add(2 * time.Minute)
	metas := []accounts.LiveAccountMeta{
		{ID: "a1", Name: "Alpha", Provider: "qoder", Enabled: true, MaxInFlight: 0},
		{ID: "a2", Name: "", Provider: "trae", Enabled: false, MaxInFlight: 3},
	}
	slots := map[string]executor.ConsoleSlot{
		"a1": {
			Ready: &ready, Hot: &hot, InFlight: 2, DownUntil: until, LastKind: "rate_limit",
		},
	}

	rows := buildOverviewAccounts(metas, slots, time.Now().UTC())
	if len(rows) != 2 {
		t.Fatalf("rows=%d", len(rows))
	}
	if rows[0].ID != "a1" || !rows[0].Ready || !rows[0].Hot || rows[0].InFlight != 2 {
		t.Fatalf("row0 = %+v", rows[0])
	}
	if rows[0].MaxInFlight != accounts.DefaultMaxInFlight {
		t.Fatalf("default max_inflight = %d", rows[0].MaxInFlight)
	}
	if rows[0].DownUntil == "" || rows[0].LastErrorKind != "rate_limit" {
		t.Fatalf("cooldown/kind = %+v", rows[0])
	}
	// Missing pool slot: keep store meta, leave live flags zero.
	if rows[1].ID != "a2" || rows[1].Name != "a2" || rows[1].Ready || rows[1].Hot || rows[1].InFlight != 0 {
		t.Fatalf("row1 = %+v", rows[1])
	}
	if rows[1].MaxInFlight != 3 {
		t.Fatalf("row1 max_inflight = %d", rows[1].MaxInFlight)
	}
}
