package runtime

import (
	"bytes"
	"context"
	"errors"
	"log"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type mutableCatalogProvider struct {
	calls  atomic.Int32
	mu     sync.RWMutex
	empty  bool
	models []providers.ModelInfo
}

func (p *mutableCatalogProvider) Models(context.Context, string) ([]providers.ModelInfo, error) {
	p.calls.Add(1)
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.empty {
		return []providers.ModelInfo{}, nil
	}
	return append([]providers.ModelInfo(nil), p.models...), nil
}

func (p *mutableCatalogProvider) set(models []providers.ModelInfo, empty bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.models = append([]providers.ModelInfo(nil), models...)
	p.empty = empty
}

type blockingEmptyCatalogProvider struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingEmptyCatalogProvider) Models(context.Context, string) ([]providers.ModelInfo, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	<-p.release
	return []providers.ModelInfo{}, nil
}

func newEmptyCatalogTestManager(now *time.Time, catalog providers.ModelCatalogProvider, health *control.CatalogHealth) *Manager {
	manager := newCatalogTestManager(now)
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Models: catalog})
	manager.providers = registry
	manager.catalogHealthRecorder = health
	manager.pool.Upsert(executor.Item{
		ID:       "acc-custom",
		Provider: "custom",
		Runtime:  string(providers.RuntimeInProcess),
	})
	return manager
}

func requireCatalogHealthRow(t *testing.T, health *control.CatalogHealth, provider string) control.CatalogProviderHealth {
	t.Helper()
	for _, row := range health.Snapshot() {
		if row.Provider == provider {
			return row
		}
	}
	t.Fatalf("catalog health row for %q missing: %+v", provider, health.Snapshot())
	return control.CatalogProviderHealth{}
}

func requireEmptyCatalogError(t *testing.T, err error) *CatalogRefreshError {
	t.Helper()
	if err == nil {
		t.Fatal("catalog refresh returned nil")
	}
	var refreshErr *CatalogRefreshError
	if !errors.As(err, &refreshErr) {
		t.Fatalf("catalog refresh error = %T %v, want *CatalogRefreshError", err, err)
	}
	if refreshErr.Type != CatalogRefreshTypeEmptyResult || refreshErr.Code != CatalogRefreshCodeEmptyModels {
		t.Fatalf("catalog refresh error type/code = %q/%q, want %q/%q",
			refreshErr.Type, refreshErr.Code, CatalogRefreshTypeEmptyResult, CatalogRefreshCodeEmptyModels)
	}
	return refreshErr
}

func TestInitialEmptyCatalogRefreshFailsThenRecovers(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	provider := &mutableCatalogProvider{}
	provider.set(nil, true)
	health := control.NewCatalogHealth()
	manager := newEmptyCatalogTestManager(&now, provider, health)
	ctx := context.Background()

	err := manager.RefreshAccountCatalogs(ctx, []string{"acc-custom"})
	refreshErr := requireEmptyCatalogError(t, err)
	if !strings.Contains(refreshErr.Error(), CatalogRefreshCodeEmptyModels) {
		t.Fatalf("error text %q lost code %q", refreshErr.Error(), CatalogRefreshCodeEmptyModels)
	}

	item, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("pool item missing")
	}
	if item.Catalog != nil || item.Models != nil || item.FreeModels != nil || !item.ModelsAt.IsZero() {
		t.Fatalf("first empty refresh published a snapshot: catalog=%v models=%v free=%v at=%v",
			item.Catalog, item.Models, item.FreeModels, item.ModelsAt)
	}
	if !manager.catalogRefreshBlocked(item.ID) {
		t.Fatal("empty catalog result did not enter failure backoff")
	}
	row := requireCatalogHealthRow(t, health, "custom")
	if row.Models != 0 || row.LastSuccessAt != "" || row.LastAttemptAt == "" || !row.Stale ||
		!strings.Contains(row.LastError, CatalogRefreshCodeEmptyModels) {
		t.Fatalf("health after first empty result = %+v, want explicit stale model-less state", row)
	}

	if err := manager.RefreshAccountCatalogsForced(ctx, []string{"acc-custom"}, false); !errors.Is(err, errCatalogRefreshBackoff) {
		t.Fatalf("automatic retry during backoff = %v, want errCatalogRefreshBackoff", err)
	}
	if calls := provider.calls.Load(); calls != 1 {
		t.Fatalf("provider calls during backoff = %d, want 1", calls)
	}

	now = now.Add(catalogFailureBackoff + time.Second)
	provider.set([]providers.ModelInfo{{
		PublicModel: "fresh",
		NativeModel: "fresh-native",
		Free:        true,
	}}, false)
	if err := manager.RefreshAccountCatalogsForced(ctx, []string{"acc-custom"}, false); err != nil {
		t.Fatalf("non-empty recovery refresh: %v", err)
	}
	if calls := provider.calls.Load(); calls != 2 {
		t.Fatalf("provider calls after recovery = %d, want 2", calls)
	}
	item, ok = manager.pool.ByID("acc-custom")
	if !ok || len(item.Catalog) != 1 || len(item.Models) == 0 || len(item.FreeModels) == 0 {
		t.Fatalf("recovery did not publish catalog: ok=%v catalog=%v models=%v free=%v",
			ok, item.Catalog, item.Models, item.FreeModels)
	}
	if manager.catalogRefreshBlocked(item.ID) {
		t.Fatal("successful recovery did not clear failure backoff")
	}
	row = requireCatalogHealthRow(t, health, "custom")
	if row.Models != 1 || row.LastSuccessAt == "" || row.Stale || row.LastError != "" {
		t.Fatalf("health after recovery = %+v, want successful non-empty state", row)
	}
}

func TestEmptyCatalogRefreshPreservesKnownGoodSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	provider := &mutableCatalogProvider{}
	provider.set([]providers.ModelInfo{{
		PublicModel: "stable",
		NativeModel: "stable-native",
		Free:        true,
	}}, false)
	health := control.NewCatalogHealth()
	manager := newEmptyCatalogTestManager(&now, provider, health)
	ctx := context.Background()

	if err := manager.RefreshAccountCatalogs(ctx, []string{"acc-custom"}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	before, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("pool item missing after seed")
	}
	seededHealth := requireCatalogHealthRow(t, health, "custom")
	if seededHealth.Models != 1 || seededHealth.Stale || seededHealth.LastSuccessAt == "" {
		t.Fatalf("seeded health = %+v, want successful model count", seededHealth)
	}
	provider.set(nil, true)

	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	err := manager.RefreshAccountCatalogs(ctx, []string{"acc-custom"})
	requireEmptyCatalogError(t, err)
	after, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("pool item missing after empty refresh")
	}
	if !reflect.DeepEqual(after.Catalog, before.Catalog) ||
		!reflect.DeepEqual(after.Models, before.Models) ||
		!reflect.DeepEqual(after.FreeModels, before.FreeModels) ||
		!reflect.DeepEqual(after.NativeModels, before.NativeModels) ||
		!after.ModelsAt.Equal(before.ModelsAt) ||
		after.CatalogClientVersion != before.CatalogClientVersion ||
		after.CatalogVersionChannel != before.CatalogVersionChannel {
		t.Fatalf("empty refresh changed known-good snapshot:\nbefore=%+v\nafter=%+v", before, after)
	}
	if !manager.catalogRefreshBlocked(after.ID) {
		t.Fatal("empty refresh over known-good snapshot did not enter backoff")
	}
	row := requireCatalogHealthRow(t, health, "custom")
	if row.Models != seededHealth.Models || row.LastSuccessAt != seededHealth.LastSuccessAt || !row.Stale ||
		!strings.Contains(row.LastError, CatalogRefreshCodeEmptyModels) {
		t.Fatalf("health after preserved snapshot = %+v, want prior model count/success time retained", row)
	}
	gotLog := output.String()
	if !strings.Contains(gotLog, "stage=result") ||
		!strings.Contains(gotLog, "type="+CatalogRefreshTypeEmptyResult) ||
		!strings.Contains(gotLog, "code="+CatalogRefreshCodeEmptyModels) {
		t.Fatalf("empty catalog log missing type/code/stage: %q", gotLog)
	}
	if strings.Contains(gotLog, "stage=decode") {
		t.Fatalf("empty catalog was mislabeled as a decode failure: %q", gotLog)
	}
}

func TestCoalescedEmptyCatalogRefreshesShareFailure(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	provider := &blockingEmptyCatalogProvider{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	t.Cleanup(func() {
		select {
		case <-provider.release:
		default:
			close(provider.release)
		}
	})
	health := control.NewCatalogHealth()
	manager := newEmptyCatalogTestManager(&now, provider, health)
	manager.pool.MergeCatalog("acc-custom", []providers.ModelInfo{{
		PublicModel: "stable",
		NativeModel: "stable-native",
		Free:        true,
	}}, "", "")
	before, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("pool item missing")
	}

	leaderDone := make(chan error, 1)
	go func() {
		leaderDone <- manager.refreshAccountModels(context.Background(), before)
	}()
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh did not start")
	}

	const followers = 8
	followerStarted := make(chan struct{}, followers)
	followerDone := make(chan error, followers)
	for i := 0; i < followers; i++ {
		go func() {
			followerStarted <- struct{}{}
			followerDone <- manager.refreshAccountModels(context.Background(), before)
		}()
	}
	for i := 0; i < followers; i++ {
		<-followerStarted
	}
	select {
	case err := <-followerDone:
		t.Fatalf("coalesced follower returned before leader completed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(provider.release)
	requireEmptyCatalogError(t, <-leaderDone)
	for i := 0; i < followers; i++ {
		requireEmptyCatalogError(t, <-followerDone)
	}
	if calls := provider.calls.Load(); calls != 1 {
		t.Fatalf("provider calls = %d, want one coalesced empty refresh", calls)
	}
	row := requireCatalogHealthRow(t, health, "custom")
	if !row.Stale || !strings.Contains(row.LastError, CatalogRefreshCodeEmptyModels) {
		t.Fatalf("coalesced health = %+v, want one stale empty-result failure", row)
	}
	after, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("pool item missing after coalesced empty refresh")
	}
	if !reflect.DeepEqual(after.Catalog, before.Catalog) ||
		!reflect.DeepEqual(after.Models, before.Models) ||
		!reflect.DeepEqual(after.FreeModels, before.FreeModels) ||
		!reflect.DeepEqual(after.NativeModels, before.NativeModels) ||
		!after.ModelsAt.Equal(before.ModelsAt) {
		t.Fatalf("coalesced empty refresh changed snapshot:\nbefore=%+v\nafter=%+v", before, after)
	}
	manager.catalogMu.Lock()
	level := manager.catalogFailures[before.ID]
	manager.catalogMu.Unlock()
	if level != 1 {
		t.Fatalf("catalog failure level = %d, want 1 after coalesced result", level)
	}
}
