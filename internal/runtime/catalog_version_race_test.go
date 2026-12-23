package runtime

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	_ "github.com/caigee-cmd/cli2api/internal/providers/kimi"
)

type blockingVersionCatalog struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingVersionCatalog) Models(context.Context, string) ([]providers.ModelInfo, error) {
	p.once.Do(func() { close(p.started) })
	<-p.release
	return []providers.ModelInfo{{PublicModel: "old-model", NativeModel: "old-model"}}, nil
}

func TestCatalogRefreshStampsVersionSelectedBeforeUpstreamCall(t *testing.T) {
	t.Setenv("CLI2API_KIMI_VERSION", "1.0.0")
	now := time.Now()
	manager := newCatalogTestManager(&now)
	catalog := &blockingVersionCatalog{started: make(chan struct{}), release: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "kimi", Models: catalog})
	manager.SetProviders(registry)
	item := executor.Item{ID: "acc", Provider: "kimi", Runtime: string(providers.RuntimeInProcess)}
	manager.Pool().Upsert(item)

	done := make(chan error, 1)
	go func() {
		done <- manager.refreshAccountModels(context.Background(), item)
	}()
	<-catalog.started
	if err := os.Setenv("CLI2API_KIMI_VERSION", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	close(catalog.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	updated, ok := manager.Pool().ByID(item.ID)
	if !ok {
		t.Fatal("catalog account missing from pool")
	}
	if updated.CatalogClientVersion != "1.0.0" || updated.CatalogVersionChannel != "kimi" {
		t.Fatalf("catalog identity = %q/%q, want request-start version 1.0.0", updated.CatalogVersionChannel, updated.CatalogClientVersion)
	}
	if !catalogIdentityStale(updated.CatalogVersionChannel, updated.CatalogClientVersion) {
		t.Fatal("catalog produced before a version promotion was marked fresh under the new version")
	}
}
