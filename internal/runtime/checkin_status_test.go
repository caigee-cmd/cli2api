package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type checkinStatusFunc func(context.Context, string) (providers.CheckinResult, error)

func (read checkinStatusFunc) CheckinStatus(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	return read(ctx, accountID)
}

func newStatusManager(t *testing.T, read providers.AccountCheckinStatusReader) (*Manager, Account) {
	t.Helper()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "checkin-status.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	t.Cleanup(func() { manager.Close() })
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID: "qoder",
		Checkin: checkinFunc(func(context.Context, string) (providers.CheckinResult, error) {
			return providers.CheckinResult{Status: "skipped"}, nil
		}),
		CheckinStatus: read,
	})
	manager.SetProviders(registry)
	enabled := true
	account, err := store.Create(context.Background(), accounts.CreateAccount{Name: "CN", Provider: "qoder", Region: "cn", Enabled: true, AutoCheckin: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	return manager, account
}

func TestSyncCheckinStatusPublishesStatusNotClaim(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{Status: "already", Message: "今日已签到"}, nil
	}))
	stream, cancel := manager.SubscribeEvents(0)
	defer cancel()
	manager.SyncCheckinStatuses(context.Background())
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-stream:
			if event.Type == events.TypeCheckin {
				t.Fatalf("status sync published a claim: %+v", event)
			}
			if event.Type != events.TypeCheckinStatus || event.AccountID != account.ID {
				continue
			}
			state, ok := event.Data.(events.CheckinStatusState)
			if !ok || state.Status != "already" || state.SyncedAt == "" {
				t.Fatalf("payload = %#v", event.Data)
			}
			return
		case <-deadline:
			t.Fatal("status sync published no checkin_status event")
		}
	}
}

func TestSyncCheckinStatusAlreadyDoesNotInventCheckinAt(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{Status: "already", Message: "今日已签到", EarliestCheckin: "10:00"}, nil
	}))
	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "already" || updated.LastCheckinSource != "upstream" ||
		updated.LastCheckinSyncedAt == "" || updated.CheckinAutoTime != "11:00" ||
		updated.LastCheckinAt != "" {
		t.Fatalf("synced=%+v", updated)
	}
	if len(mustCheckinRecords(t, manager, account.ID)) != 0 {
		t.Fatal("status sync must not add a check-in history record")
	}
}

func TestSyncCheckinStatusAlreadyPreservesPreviousLocalCheckinAt(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{Status: "already", Message: "今日已签到"}, nil
	}))
	previous := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	if err := manager.store.RecordCheckin(context.Background(), account.ID, "success", "previous local claim", previous); err != nil {
		t.Fatal(err)
	}

	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "already" || updated.LastCheckinSource != "upstream" || updated.LastCheckinSyncedAt == "" {
		t.Fatalf("status sync did not persist observation metadata: %+v", updated)
	}
	if want := previous.Format(time.RFC3339Nano); updated.LastCheckinAt != want {
		t.Fatalf("status sync changed LastCheckinAt=%q, want previous local timestamp %q", updated.LastCheckinAt, want)
	}
}

func TestSyncCheckinStatusPendingKeepsLastAttemptAndDerivesOneHour(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{Status: "pending", Message: "上游显示今日未签到", EarliestCheckin: "00:00"}, nil
	}))
	if err := manager.store.RecordCheckin(context.Background(), account.ID, "success", "claimed", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "success" {
		// Within the post-check-in grace window the fresh local success stands.
		t.Fatalf("grace clobbered=%+v", updated)
	}
	if updated.CheckinAutoTime != "01:00" {
		t.Fatalf("auto time=%q want 01:00", updated.CheckinAutoTime)
	}
	if updated.LastCheckinSource != "local" {
		t.Fatalf("grace must keep the local source, got %q", updated.LastCheckinSource)
	}
}

func TestSyncCheckinStatusPendingWinsAfterGrace(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{Status: "pending", Message: "上游显示今日未签到", EarliestCheckin: "00:00"}, nil
	}))
	old := time.Now().UTC().Add(-time.Hour)
	if err := manager.store.RecordCheckin(context.Background(), account.ID, "success", "claimed", old); err != nil {
		t.Fatal(err)
	}
	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "pending" || updated.LastCheckinSource != "upstream" || updated.CheckinAutoTime != "01:00" {
		t.Fatalf("pending=%+v", updated)
	}
	if updated.LastCheckinAt == "" {
		t.Fatal("pending sync erased the last real attempt timestamp")
	}
}

func TestSyncCheckinStatusErrorMarksUnknownWithoutFakeCheckin(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		return providers.CheckinResult{}, errors.New("upstream unavailable")
	}))
	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "unknown" || updated.LastCheckinSource != "upstream" ||
		updated.LastCheckinAt != "" || updated.CheckinAutoTime != "11:00" {
		t.Fatalf("unknown=%+v", updated)
	}
}

func TestSyncCheckinStatusDoesNotOverwriteCheckinFinishedDuringProbe(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		close(started)
		<-release
		return providers.CheckinResult{Status: "pending", Message: "上游显示今日未签到", EarliestCheckin: "10:00"}, nil
	}))
	done := make(chan struct{})
	go func() {
		manager.SyncCheckinStatuses(context.Background())
		close(done)
	}()
	<-started
	// The probe is still in flight when a real check-in lands.
	if err := manager.store.RecordCheckin(context.Background(), account.ID, "success", "claimed while probing", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "success" || updated.LastCheckinSource != "local" {
		t.Fatalf("a stale probe overwrote the check-in: %+v", updated)
	}
	if updated.LastCheckinMsg != "claimed while probing" {
		t.Fatalf("message=%q", updated.LastCheckinMsg)
	}
}

func TestSyncCheckinStatusUnknownKeepsRealLocalSuccess(t *testing.T) {
	manager, account := newStatusManager(t, checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
		// A provisional rollover answer: the provider cannot yet confirm today.
		return providers.CheckinResult{Status: "unknown", Message: "上游日界尚未确认，稍后复核", EarliestCheckin: "00:00"}, nil
	}))
	loc := time.FixedZone("UTC+8", 8*3600)
	nowLocal := time.Now().In(loc)
	claimed := nowLocal.Add(-2 * time.Hour)
	if claimed.Format("2006-01-02") != nowLocal.Format("2006-01-02") {
		claimed = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 1, 0, 0, loc)
	}
	if err := manager.store.RecordCheckin(context.Background(), account.ID, "success", "claimed earlier", claimed.UTC()); err != nil {
		t.Fatal(err)
	}
	manager.SyncCheckinStatuses(context.Background())
	updated, err := manager.store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "success" || updated.LastCheckinSource != "local" {
		t.Fatalf("unknown must not erase a successful local day: %+v", updated)
	}
}

func mustCheckinRecords(t *testing.T, manager *Manager, id string) []accounts.CheckinRecord {
	t.Helper()
	records, err := manager.store.ListCheckinRecords(context.Background(), id, 20)
	if err != nil {
		t.Fatal(err)
	}
	return records
}
