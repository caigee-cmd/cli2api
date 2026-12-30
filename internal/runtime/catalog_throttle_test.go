package runtime

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type countingModelsProvider struct {
	calls  atomic.Int32
	fail   atomic.Bool
	models []providers.ModelInfo
}

type blockingModelsProvider struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingModelsProvider) Models(context.Context, string) ([]providers.ModelInfo, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	<-p.release
	return []providers.ModelInfo{{PublicModel: "m", NativeModel: "m"}}, nil
}

func (p *countingModelsProvider) Models(context.Context, string) ([]providers.ModelInfo, error) {
	p.calls.Add(1)
	if p.fail.Load() {
		return nil, errors.New(`{"code":"GROUP_CLOSED","message":"API key group is not open yet"}`)
	}
	return p.models, nil
}

type countingCatalogHealth struct {
	failures int
	lastErr  error
}

func (h *countingCatalogHealth) Attempt(string)              {}
func (h *countingCatalogHealth) Success(string, int, string) {}
func (h *countingCatalogHealth) Failure(_ string, err error) { h.failures++; h.lastErr = err }

func newCatalogTestManager(now *time.Time) *Manager {
	return &Manager{
		pool:           NewPool(nil, nil),
		catalogRetryAt: map[string]time.Time{},
		catalogLogs:    map[string]catalogLogState{},
		catalogClock:   func() time.Time { return *now },
	}
}

func TestEnsureModelCatalogsBacksOffFailedAutomaticRefresh(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	fake := &countingModelsProvider{models: []providers.ModelInfo{{PublicModel: "m", NativeModel: "m"}}}
	fake.fail.Store(true)
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Models: fake})
	manager.providers = registry
	manager.pool.Upsert(executor.Item{ID: "acc-custom", Provider: "custom", Runtime: string(providers.RuntimeInProcess)})
	ctx := context.Background()

	manager.EnsureModelCatalogs(ctx, false)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("initial refresh calls = %d, want 1", got)
	}

	// Automatic refreshes inside the failure backoff must not re-probe.
	manager.EnsureModelCatalogs(ctx, false)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("immediate automatic retry calls = %d, want 1", got)
	}
	now = now.Add(catalogFailureBackoff - time.Second)
	manager.EnsureModelCatalogs(ctx, false)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("retry before backoff expiry calls = %d, want 1", got)
	}

	// Forced refresh (startup/manual) bypasses the automatic backoff.
	manager.EnsureModelCatalogs(ctx, true)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 2 {
		t.Fatalf("forced refresh calls = %d, want 2", got)
	}

	// Once the backoff expires the next automatic refresh runs and succeeds,
	// clearing the failure state.
	fake.fail.Store(false)
	now = now.Add(catalogFailureBackoff + time.Second)
	manager.EnsureModelCatalogs(ctx, false)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 3 {
		t.Fatalf("post-backoff automatic refresh calls = %d, want 3", got)
	}
	item, ok := manager.pool.ByID("acc-custom")
	if !ok || len(item.Models) == 0 {
		t.Fatalf("catalog not populated after success: %+v", item)
	}

	// Success cleared the retry gate: invalidating the catalog allows an
	// immediate automatic refresh instead of waiting another backoff window.
	manager.pool.RemoveModel("acc-custom", "m")
	fake.fail.Store(true)
	manager.EnsureModelCatalogs(ctx, false)
	manager.bgWG.Wait()
	if got := fake.calls.Load(); got != 4 {
		t.Fatalf("refresh after success calls = %d, want 4", got)
	}
}

func TestRefreshAccountCatalogsBulkHonorsFailureBackoff(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	fake := &countingModelsProvider{}
	fake.fail.Store(true)
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Models: fake})
	manager.providers = registry
	manager.pool.Upsert(executor.Item{ID: "acc-custom", Provider: "custom", Runtime: string(providers.RuntimeInProcess)})
	ctx := context.Background()

	if err := manager.RefreshAccountCatalogsForced(ctx, nil, false); err != nil {
		t.Fatalf("automatic bulk refresh: %v", err)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("initial bulk refresh calls=%d, want 1", got)
	}
	// A periodic L1 refresh is automatic. It must not bypass the account's
	// failure backoff and increment the escalation level again.
	if err := manager.RefreshAccountCatalogsForced(ctx, nil, false); err != nil {
		t.Fatalf("backed-off bulk refresh: %v", err)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("bulk refresh during backoff calls=%d, want 1", got)
	}
	if err := manager.RefreshAccountCatalogsForced(ctx, []string{"acc-custom"}, false); !errors.Is(err, errCatalogRefreshBackoff) {
		t.Fatalf("automatic named refresh error=%v, want backoff sentinel", err)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("automatic named refresh during backoff calls=%d, want 1", got)
	}
	item, ok := manager.pool.ByID("acc-custom")
	if !ok {
		t.Fatal("account disappeared")
	}
	if err := manager.refreshAccountModels(ctx, item); !errors.Is(err, errCatalogRefreshBackoff) {
		t.Fatalf("direct automatic refresh error=%v, want backoff sentinel", err)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("direct automatic refresh during backoff calls=%d, want 1", got)
	}

	// An explicit account refresh is operator/request driven and may retry now.
	if err := manager.RefreshAccountCatalogs(ctx, []string{"acc-custom"}); err == nil {
		t.Fatal("explicit failing refresh returned nil")
	}
	if got := fake.calls.Load(); got != 2 {
		t.Fatalf("explicit refresh calls=%d, want 2", got)
	}

	fake.fail.Store(false)
	now = now.Add(catalogFailureSecondBackoff + time.Second)
	if err := manager.RefreshAccountCatalogsForced(ctx, nil, false); err != nil {
		t.Fatalf("refresh after backoff: %v", err)
	}
	if got := fake.calls.Load(); got != 3 {
		t.Fatalf("refresh after backoff calls=%d, want 3", got)
	}
}

func TestConcurrentCatalogRefreshesCoalescePerAccount(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	provider := &blockingModelsProvider{started: make(chan struct{}), release: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Models: provider})
	manager.providers = registry
	item := executor.Item{ID: "acc-custom", Provider: "custom", Runtime: string(providers.RuntimeInProcess)}
	manager.pool.Upsert(item)

	const workers = 16
	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(workers)
	var done sync.WaitGroup
	done.Add(workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer done.Done()
			ready.Done()
			<-start
			errs <- manager.refreshAccountModels(context.Background(), item)
		}()
	}
	ready.Wait()
	close(start)
	<-provider.started
	// Let the remaining callers observe the in-flight leader before it returns.
	time.Sleep(50 * time.Millisecond)
	close(provider.release)
	done.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("coalesced refresh: %v", err)
		}
	}
	if calls := provider.calls.Load(); calls != 1 {
		t.Fatalf("provider calls=%d, want 1 coalesced refresh", calls)
	}
}

func TestCatalogFailureLogThrottlesIdenticalErrorsAndKeepsHealth(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	item := executor.Item{ID: "acc-custom", Provider: "custom"}
	health := &countingCatalogHealth{}
	manager.catalogHealthRecorder = health

	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	groupClosed := errors.New(`{"code":"GROUP_CLOSED","message":"API key group is not open yet"}`)
	manager.recordCatalogFailure(item, groupClosed)
	manager.logCatalogErr(item, groupClosed)
	manager.recordCatalogFailure(item, groupClosed)
	manager.logCatalogErr(item, groupClosed)
	if health.failures != 2 || health.lastErr != groupClosed {
		t.Fatalf("health failures=%d last=%v, want 2 and last error retained", health.failures, health.lastErr)
	}
	if lines := strings.Count(output.String(), "catalog refresh failed"); lines != 1 {
		t.Fatalf("log lines = %d, want 1 (identical failure throttled): %q", lines, output.String())
	}

	now = now.Add(catalogFailureLogInterval)
	manager.logCatalogErr(item, groupClosed)
	if lines := strings.Count(output.String(), "catalog refresh failed"); lines != 2 {
		t.Fatalf("log lines after interval = %d, want 2: %q", lines, output.String())
	}

	other := errors.New("catalog endpoint returned 500")
	manager.logCatalogErr(item, other)
	if lines := strings.Count(output.String(), "catalog refresh failed"); lines != 3 {
		t.Fatalf("different failure must log immediately, lines=%d: %q", lines, output.String())
	}

	manager.noteCatalogSuccess(item.ID)
	manager.logCatalogErr(item, groupClosed)
	if lines := strings.Count(output.String(), "catalog refresh failed"); lines != 4 {
		t.Fatalf("failure after success must log immediately, lines=%d: %q", lines, output.String())
	}
}

func TestCatalogEscalationLogOnlyForAuth(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	item := executor.Item{ID: "acc-custom", Provider: "custom"}

	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	temporary := &providers.Error{Kind: "unavailable", Status: 503, Code: "GROUP_CLOSED", Message: "group closed"}
	for i := 0; i < catalogFailureEscalateLevel; i++ {
		manager.recordCatalogFailure(item, temporary)
	}
	if strings.Contains(output.String(), "keeps failing") {
		t.Fatalf("temporary provider outage must not emit the auth escalation alarm: %q", output.String())
	}

	manager.noteCatalogSuccess(item.ID)
	auth := &providers.Error{Kind: "auth", Status: 401, Message: "refresh token expired"}
	for i := 0; i < catalogFailureEscalateLevel; i++ {
		manager.recordCatalogFailure(item, auth)
	}
	if !strings.Contains(output.String(), "keeps failing") {
		t.Fatalf("auth failure must keep the actionable escalation alarm: %q", output.String())
	}
}

func TestCatalogErrorLogPreservesProviderEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	item := executor.Item{ID: "acc-custom", Provider: "custom"}
	groupClosed := &providers.Error{
		Kind:    "unavailable",
		Status:  503,
		Code:    "GROUP_CLOSED",
		Message: "API Key 所属分组未到开启时间",
	}

	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })

	manager.logCatalogErr(item, groupClosed)
	got := output.String()
	if strings.Contains(got, "catalog refresh failed") || !strings.Contains(got, "catalog refresh deferred") {
		t.Fatalf("temporary GROUP_CLOSED must be logged as deferred: %q", got)
	}
	if strings.Contains(got, "stage=decode") || !strings.Contains(got, "stage=provider") {
		t.Fatalf("provider error was logged as a decode failure: %q", got)
	}
	if !strings.Contains(got, "GROUP_CLOSED") || !strings.Contains(got, "API Key") {
		t.Fatalf("provider error details were lost: %q", got)
	}
}

func TestEnsureModelCatalogsCoalescesConcurrentAutomaticPasses(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	manager := newCatalogTestManager(&now)
	var clockReads atomic.Int64
	manager.catalogClock = func() time.Time {
		clockReads.Add(1)
		return now
	}
	provider := &blockingModelsProvider{started: make(chan struct{}), release: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Models: provider})
	manager.providers = registry
	manager.pool.Upsert(executor.Item{ID: "acc-custom", Provider: "custom", Runtime: string(providers.RuntimeInProcess)})

	var callers sync.WaitGroup
	for i := 0; i < 32; i++ {
		callers.Add(1)
		go func() {
			defer callers.Done()
			manager.EnsureModelCatalogs(context.Background(), false)
		}()
	}
	callers.Wait()
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog refresh did not start")
	}
	if calls := provider.calls.Load(); calls != 1 {
		t.Fatalf("provider calls while first pass is blocked = %d, want 1", calls)
	}
	before := clockReads.Load()
	manager.EnsureModelCatalogs(context.Background(), false)
	if reads := clockReads.Load() - before; reads != 0 {
		t.Errorf("automatic pass read the catalog clock %d times before checking the in-flight pass", reads)
	}
	close(provider.release)
	manager.bgWG.Wait()
	if calls := provider.calls.Load(); calls != 1 {
		t.Fatalf("provider calls after coalesced pass = %d, want 1", calls)
	}
}
