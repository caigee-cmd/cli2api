package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// TestStoreMaintenanceUpserts confirms the maintenance table starts empty, an
// upsert only touches its own columns, and a failure count resets on success.
func TestStoreMaintenanceUpserts(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	created, err := store.Create(ctx, accounts.CreateAccount{Name: "Maintenance", Enabled: true, MaxInFlight: 1})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := store.GetMaintenance(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if empty.AccountID != created.ID || empty.LastRefreshAt != "" || empty.RefreshFailures != 0 || empty.QuotaRefreshMins != 0 {
		t.Fatalf("empty state=%+v", empty)
	}

	first := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := store.SaveMaintenanceRefresh(ctx, created.ID, first, 3); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMaintenanceProbe(ctx, created.ID, first.Add(time.Minute), 2); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMaintenanceQuotaMinutes(ctx, created.ID, 45); err != nil {
		t.Fatal(err)
	}
	state, err := store.GetMaintenance(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.RefreshFailures != 3 || state.ProbeFailures != 2 || state.QuotaRefreshMins != 45 {
		t.Fatalf("state=%+v", state)
	}
	if state.LastRefreshAt != first.Format(time.RFC3339) {
		t.Fatalf("last_refresh_at=%q", state.LastRefreshAt)
	}

	second := first.Add(time.Hour)
	if err := store.SaveMaintenanceRefresh(ctx, created.ID, second, 0); err != nil {
		t.Fatal(err)
	}
	state, err = store.GetMaintenance(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.RefreshFailures != 0 || state.ProbeFailures != 2 {
		t.Fatalf("probe column was clobbered: %+v", state)
	}
	states, err := store.ListMaintenance(ctx)
	if err != nil || len(states) != 1 || states[0].AccountID != created.ID {
		t.Fatalf("states=%+v err=%v", states, err)
	}
}

// TestStoreRecordCheckinSource proves the ledger keeps the attempt origin so
// the console can separate a manual click from a scheduled pass.
func TestStoreRecordCheckinSource(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create(ctx, accounts.CreateAccount{Name: "Checkin", Enabled: true, MaxInFlight: 1})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	if err := store.RecordCheckinSource(ctx, created.ID, "success", "claimed", "scheduled", at); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordCheckinSource(ctx, created.ID, "success", "claimed", "manual", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	records, err := store.ListCheckinRecords(ctx, created.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records=%d", len(records))
	}
	// Newest first.
	if records[0].Source != "manual" || records[1].Source != "scheduled" {
		t.Fatalf("sources=%q,%q", records[0].Source, records[1].Source)
	}
}
