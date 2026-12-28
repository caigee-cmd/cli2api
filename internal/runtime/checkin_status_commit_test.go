package runtime

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type staleCheckinStatusStore struct {
	*sqlstore.Store
	blockNext atomic.Bool
	captured  chan struct{}
	release   chan struct{}
}

func (s *staleCheckinStatusStore) Get(ctx context.Context, id string) (accounts.Account, error) {
	if s.blockNext.CompareAndSwap(true, false) {
		account, err := s.Store.Get(ctx, id)
		close(s.captured)
		<-s.release
		return account, err
	}
	return s.Store.Get(ctx, id)
}

func TestCheckinStatusCannotOverwriteClaimAfterLastRead(t *testing.T) {
	base, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "checkin-commit.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := &staleCheckinStatusStore{
		Store:    base,
		captured: make(chan struct{}),
		release:  make(chan struct{}),
	}
	t.Cleanup(func() { _ = store.Close() })
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	t.Cleanup(func() { _ = manager.Close() })

	claimStarted := make(chan struct{})
	claimContinue := make(chan struct{})
	claimDone := make(chan struct{})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID: "qoder",
		Checkin: checkinFunc(func(context.Context, string) (providers.CheckinResult, error) {
			close(claimStarted)
			<-claimContinue
			return providers.CheckinResult{Status: "success", Message: "claimed"}, nil
		}),
		CheckinStatus: checkinStatusFunc(func(context.Context, string) (providers.CheckinResult, error) {
			store.blockNext.Store(true)
			return providers.CheckinResult{Status: "pending", Message: "stale pending"}, nil
		}),
	})
	manager.SetProviders(registry)
	account, err := store.Create(context.Background(), accounts.CreateAccount{
		Name: "Qoder", Provider: "qoder", Region: "cn", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	statusDone := make(chan struct{})
	go func() {
		manager.SyncCheckinStatuses(context.Background())
		close(statusDone)
	}()
	select {
	case <-store.captured:
	case <-time.After(2 * time.Second):
		t.Fatal("status probe did not reach its final account read")
	}

	go func() {
		defer close(claimDone)
		if _, err := manager.CheckinAccount(context.Background(), account.ID); err != nil {
			t.Errorf("check-in failed: %v", err)
		}
	}()
	select {
	case <-claimStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("claim did not start")
	}
	close(claimContinue)
	close(store.release)
	select {
	case <-claimDone:
	case <-time.After(2 * time.Second):
		t.Fatal("claim did not commit")
	}
	select {
	case <-statusDone:
	case <-time.After(2 * time.Second):
		t.Fatal("status probe did not finish")
	}

	updated, err := base.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastCheckinStatus != "success" || updated.LastCheckinSource != "local" || updated.LastCheckinMsg != "claimed" {
		t.Fatalf("stale status overwrote completed claim: %+v", updated)
	}
}
