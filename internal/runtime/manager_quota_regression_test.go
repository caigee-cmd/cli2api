package runtime

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func newQuotaRegressionManager(t *testing.T) (*Manager, Account) {
	t.Helper()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	t.Cleanup(func() { manager.Close() })
	account, err := store.Create(context.Background(), accounts.CreateAccount{
		Name: "quota", Provider: "qoder", Region: "cn", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	manager.pool.Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: "in_process"})
	return manager, account
}

func TestPlanOnlyQuotaObservationStaysUnknownWithoutZeroRemaining(t *testing.T) {
	info := &providers.QuotaInfo{Unit: "balance", Plan: "Free Tier", ProviderID: "custom", FetchedAt: "2026-12-24T00:00:00Z"}
	snap := quotaSnapshotFromInfo(info)
	if snap == nil || snap.Confidence != "unknown" {
		t.Fatalf("plan-only snapshot = %+v", snap)
	}
	fact := quotaFactFromObservation(info, snap, AccountEventSourceProber)
	if fact == nil || fact.Confidence != providers.QuotaConfidenceUnknown || fact.Remaining != nil {
		t.Fatalf("plan-only quota fact = %+v, want unknown with nil remaining", fact)
	}
}

func quotaCooled(manager *Manager, accountID string) bool {
	item, ok := manager.pool.ByID(accountID)
	return ok && item.AccountUpstreamQuotaCooling(time.Now())
}

func markQuotaFailure(manager *Manager, accountID string) {
	manager.pool.MarkClassified(accountID, executor.Classified{
		Kind: accounts.KindQuota, Message: "quota exhausted", Cooldown: time.Hour,
	})
}

func storedQuota(t *testing.T, manager *Manager, accountID string) *QuotaSnapshot {
	t.Helper()
	account, err := manager.store.Get(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	return account.Quota
}

type workerQuotaStub struct {
	providers.WorkerRuntime
	quota func(context.Context, string, string, bool) (*providers.WorkerQuota, error)
}

func (s workerQuotaStub) WorkerQuota(ctx context.Context, workerURL, proxyAPIKey string, force bool) (*providers.WorkerQuota, error) {
	return s.quota(ctx, workerURL, proxyAPIKey, force)
}

// An all-zero worker payload without presence bits is an unknown sample: it
// must not overwrite a real snapshot and must not clear a quota cooldown.
func TestWorkerQuotaUnknownZeroDoesNotPersistOrRecover(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	seed := &QuotaSnapshot{Total: 100, Remaining: 50, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := manager.store.SaveQuota(context.Background(), account.ID, seed); err != nil {
		t.Fatal(err)
	}
	manager.pool.MergeQuota(account.ID, seed)
	markQuotaFailure(manager, account.ID)
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Worker: workerQuotaStub{quota: func(context.Context, string, string, bool) (*providers.WorkerQuota, error) {
		return &providers.WorkerQuota{}, nil
	}}})
	manager.SetProviders(registry)
	if err := manager.fetchQuota(context.Background(), account.ID, "http://worker", false); err != nil {
		t.Fatal(err)
	}
	got := storedQuota(t, manager, account.ID)
	if got == nil || got.Total != 100 || got.Remaining != 50 {
		t.Fatalf("stored quota = %+v, want prior 100/50", got)
	}
	if !quotaCooled(manager, account.ID) {
		t.Fatal("unknown zero sample cleared the cooldown")
	}
}

func TestWorkerQuotaPositivePersistsAndClearsGeneration(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	seed := &QuotaSnapshot{Total: 10, Remaining: 0, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	manager.pool.MergeQuota(account.ID, seed)
	markQuotaFailure(manager, account.ID)
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Worker: workerQuotaStub{quota: func(context.Context, string, string, bool) (*providers.WorkerQuota, error) {
		return &providers.WorkerQuota{Total: 100, Remaining: 100, Unit: "credits"}, nil
	}}})
	manager.SetProviders(registry)
	if err := manager.fetchQuota(context.Background(), account.ID, "http://worker", false); err != nil {
		t.Fatal(err)
	}
	got := storedQuota(t, manager, account.ID)
	if got == nil || got.Total != 100 || got.Remaining != 100 {
		t.Fatalf("stored quota = %+v, want 100/100", got)
	}
	if quotaCooled(manager, account.ID) {
		t.Fatal("positive worker sample did not clear cooldown")
	}
}

// A probe that captured an older generation cannot clear a cooldown written by
// a newer quota failure.
func TestStaleQuotaProbeCannotClearNewerCooldownGeneration(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	manager.pool.MergeQuota(account.ID, &QuotaSnapshot{Total: 10, Remaining: 0, FetchedAt: time.Now().UTC().Format(time.RFC3339)})
	markQuotaFailure(manager, account.ID)
	staleGeneration := manager.pool.AccountQuotaCooldownGeneration(account.ID)
	manager.pool.ClearAccountQuotaCooldown(account.ID)
	markQuotaFailure(manager, account.ID)
	info := &providers.QuotaInfo{
		ProviderID: "qoder", Total: 100, Remaining: 100, Unit: "credits",
		Windows: []providers.QuotaWindow{{ID: "credits", Total: 100, Remaining: 100, Unit: "credits"}},
	}
	manager.publishQuotaSample(context.Background(), account.ID, quotaSample{
		info: info, snapshot: quotaSnapshotFromInfo(info),
	}, true, staleGeneration)
	if !quotaCooled(manager, account.ID) {
		t.Fatal("stale probe cleared the newer cooldown generation")
	}
}

func TestForcedQuotaUnknownZeroDoesNotPersist(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	manager.persistQuota(context.Background(), account.ID, &QuotaSnapshot{
		Total: 100, Remaining: 100, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339),
	})
	manager.refreshForcedQuotaSnapshot(context.Background(), account.ID, forcedQuotaStub(func(context.Context, string, bool) (*QuotaSnapshot, error) {
		return &QuotaSnapshot{}, nil
	}))
	if got := storedQuota(t, manager, account.ID); got == nil || got.Remaining != 100 {
		t.Fatalf("stored quota = %+v, want prior snapshot", got)
	}
}

func TestForcedQuotaPositiveClearsCooldown(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	manager.pool.MergeQuota(account.ID, &QuotaSnapshot{Total: 10, Remaining: 0, FetchedAt: time.Now().UTC().Format(time.RFC3339)})
	markQuotaFailure(manager, account.ID)
	manager.refreshForcedQuotaSnapshot(context.Background(), account.ID, forcedQuotaStub(func(context.Context, string, bool) (*QuotaSnapshot, error) {
		return &QuotaSnapshot{Total: 100, Remaining: 100, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339)}, nil
	}))
	if quotaCooled(manager, account.ID) {
		t.Fatal("positive forced snapshot did not clear cooldown")
	}
}

func TestReadOnlyQuotaProbeDoesNotPersistOrRecover(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	seed := &QuotaSnapshot{Total: 10, Remaining: 0, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339)}
	manager.pool.MergeQuota(account.ID, seed)
	if err := manager.store.SaveQuota(context.Background(), account.ID, seed); err != nil {
		t.Fatal(err)
	}
	markQuotaFailure(manager, account.ID)
	info := &providers.QuotaInfo{
		ProviderID: "qoder", Total: 100, Remaining: 100, Unit: "credits",
		Windows: []providers.QuotaWindow{{ID: "credits", Total: 100, Remaining: 100, Unit: "credits"}},
	}
	manager.publishQuotaSample(context.Background(), account.ID, quotaSample{
		info: info, snapshot: quotaSnapshotFromInfo(info),
	}, false, 0)
	if got := storedQuota(t, manager, account.ID); got == nil || got.Remaining != 0 {
		t.Fatalf("read-only probe wrote quota: %+v", got)
	}
	if !quotaCooled(manager, account.ID) {
		t.Fatal("read-only probe cleared cooldown")
	}
}

func TestKiroOveragePreservedAcrossQuotaRefresh(t *testing.T) {
	manager, account := newQuotaRegressionManager(t)
	seed := &QuotaSnapshot{
		Total: 100, Remaining: 100, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339),
		OverageStatus: "ENABLED", OverageCapability: "OVERAGE_CAPABLE", OverageCap: 50,
	}
	manager.pool.MergeQuota(account.ID, seed)
	if err := manager.store.SaveQuota(context.Background(), account.ID, seed); err != nil {
		t.Fatal(err)
	}
	info := &providers.QuotaInfo{
		ProviderID: "kiro", Total: 100, Remaining: 100, Unit: "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
		Windows:   []providers.QuotaWindow{{ID: "credits", Total: 100, Remaining: 100, Unit: "credits"}},
	}
	manager.publishQuotaSample(context.Background(), account.ID, quotaSample{
		info: info, snapshot: quotaSnapshotFromInfo(info),
	}, true, 0)
	if got := storedQuota(t, manager, account.ID); got == nil || got.OverageStatus != "ENABLED" {
		t.Fatalf("kiro overage switch lost on refresh: %+v", got)
	}
}

type forcedQuotaStub func(context.Context, string, bool) (*QuotaSnapshot, error)

func (f forcedQuotaStub) QuotaSnapshot(ctx context.Context, accountID string, force bool) (*QuotaSnapshot, error) {
	return f(ctx, accountID, force)
}

// A published quota observation must leave a provider-neutral durable fact
// with its confidence provenance. A later unknown/estimated worker sample
// must not overwrite the confirmed fact or turn unknown into zero.
func TestManagerPublishQuotaPersistsMonotonicQuotaFact(t *testing.T) {
	ctx := context.Background()
	manager, account := newQuotaRegressionManager(t)
	store, ok := manager.store.(*sqlstore.Store)
	if !ok {
		t.Fatalf("manager store = %T, want *store.Store", manager.store)
	}
	info := &providers.QuotaInfo{
		ProviderID: "qoder", Total: 100, Remaining: 40, Unit: "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
		Windows:   []providers.QuotaWindow{{ID: "credits", Total: 100, Remaining: 40, Unit: "credits"}},
	}
	published := manager.publishQuotaSample(ctx, account.ID, quotaSample{
		info: info, snapshot: quotaSnapshotFromInfo(info), source: AccountEventSourceProber,
	}, true, 0)
	if published == nil {
		t.Fatal("confirmed quota sample was not published")
	}
	record, err := store.LatestQuotaFact(ctx, account.ID)
	if err != nil {
		t.Fatalf("read latest quota fact: %v", err)
	}
	if record.Fact.Confidence != providers.QuotaConfidenceConfirmed ||
		record.Fact.Remaining == nil || *record.Fact.Remaining != 40 ||
		record.Fact.Total == nil || *record.Fact.Total != 100 ||
		record.StateVersion == 0 || record.Fact.RawPayloadHash == "" {
		t.Fatalf("confirmed quota fact = %+v", record)
	}
	if record.Fact.Source != AccountEventSourceProber {
		t.Fatalf("quota fact source = %q", record.Fact.Source)
	}
	confirmedVersion := record.StateVersion

	// A weaker estimated/legacy worker sample must not replace the confirmed fact.
	estimatedInfo := &providers.QuotaInfo{
		ProviderID: "qoder", Total: 100, Remaining: 5, Unit: "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
		Windows:   []providers.QuotaWindow{{ID: "credits", Total: 100, Remaining: 5, Unit: "credits"}},
	}
	manager.publishQuotaSample(ctx, account.ID, quotaSample{
		info: estimatedInfo, snapshot: quotaSnapshotFromInfo(estimatedInfo), source: AccountEventSourceWorker,
	}, true, 0)
	after, err := store.LatestQuotaFact(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.StateVersion != confirmedVersion || after.Fact.Confidence != providers.QuotaConfidenceConfirmed ||
		after.Fact.Remaining == nil || *after.Fact.Remaining != 40 {
		t.Fatalf("estimated worker sample overwrote confirmed fact: %+v", after)
	}

	// An unknown quota fact keeps Remaining/Total nil rather than inventing 0.
	unknown := providers.UnknownQuotaFact(AccountEventSourceProber)
	if _, err := store.SaveQuotaFact(ctx, account.ID, confirmedVersion+1, time.Now().UTC(), unknown); err != nil {
		t.Fatalf("save unknown quota fact: %v", err)
	}
	// The confirmed fact still wins because unknown cannot downgrade it.
	stillConfirmed, err := store.LatestQuotaFact(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillConfirmed.Fact.Confidence != providers.QuotaConfidenceConfirmed || stillConfirmed.Fact.Remaining == nil ||
		stillConfirmed.Fact.IsUnknown() {
		t.Fatalf("unknown fact downgraded confirmed state: %+v", stillConfirmed)
	}
}
