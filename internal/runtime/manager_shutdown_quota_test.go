package runtime_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type blockingQuotaProber struct {
	started chan struct{}
	release chan struct{}
}

func (p *blockingQuotaProber) Probe(context.Context, string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

func (p *blockingQuotaProber) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	close(p.started)
	<-p.release
	return nil, nil
}

// TestManagerCloseWaitsForAsyncQuotaFetch keeps async post-probe quota work
// under the Manager lifecycle so shutdown cannot race a quota write against a
// closing store.
func TestManagerCloseWaitsForAsyncQuotaFetch(t *testing.T) {
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Quota", Provider: "workbuddy", Region: "cn", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	manager := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	prober := &blockingQuotaProber{started: make(chan struct{}), release: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Prober: prober})
	manager.SetProviders(registry)
	manager.Pool().Upsert(executor.Item{
		ID: account.ID, Provider: "workbuddy", Region: "cn",
		Runtime: string(providers.RuntimeInProcess),
	})

	if err := manager.RefreshAccount(ctx, account.ID, false); err != nil {
		t.Fatalf("refresh account: %v", err)
	}
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("async quota fetch did not start")
	}
	closed := make(chan struct{})
	go func() {
		_ = manager.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Manager.Close returned while async quota fetch was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(prober.release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Manager.Close did not return after quota fetch finished")
	}
}
