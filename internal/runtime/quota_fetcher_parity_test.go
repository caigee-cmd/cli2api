package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// parityQuotaUpstream is a fake upstream serving both quota seams: the
// in-process AccountProber and the legacy WorkerRuntime. Parameterized tests
// assert both produce identical state machine, pool, store and recovery facts.
type parityQuotaUpstream struct {
	mu      sync.Mutex
	info    *providers.QuotaInfo
	worker  *providers.WorkerQuota
	err     error
	block   chan struct{}
	started chan struct{}
	calls   int
}

func (u *parityQuotaUpstream) set(info *providers.QuotaInfo, worker *providers.WorkerQuota, err error) {
	u.mu.Lock()
	u.info = info
	u.worker = worker
	u.err = err
	u.mu.Unlock()
}

func (u *parityQuotaUpstream) setBlock(block chan struct{}, started chan struct{}) {
	u.mu.Lock()
	u.block = block
	u.started = started
	u.mu.Unlock()
}

func (u *parityQuotaUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func (u *parityQuotaUpstream) begin(ctx context.Context) {
	u.mu.Lock()
	u.calls++
	started := u.started
	block := u.block
	u.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
}

func (u *parityQuotaUpstream) Probe(context.Context, string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

func (u *parityQuotaUpstream) Quota(ctx context.Context, _ string) (*providers.QuotaInfo, error) {
	u.begin(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return nil, u.err
	}
	return u.info, nil
}

func (u *parityQuotaUpstream) workerQuota(ctx context.Context) (*providers.WorkerQuota, error) {
	u.begin(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return nil, u.err
	}
	return u.worker, nil
}

type parityWorkerRuntime struct {
	providers.WorkerRuntime
	upstream *parityQuotaUpstream
}

func (w parityWorkerRuntime) WorkerQuota(ctx context.Context, _, _ string, _ bool) (*providers.WorkerQuota, error) {
	return w.upstream.workerQuota(ctx)
}

type quotaParityFixture struct {
	manager  *Manager
	account  accounts.Account
	upstream *parityQuotaUpstream
	fetch    func(ctx context.Context) error
	source   string
}

func parityQuotaInfo(fetchedAt string, total, remaining float64, exceeded bool) *providers.QuotaInfo {
	return &providers.QuotaInfo{
		ProviderID: "qoder",
		Total:      total,
		Remaining:  remaining,
		Used:       total - remaining,
		Unit:       "credits",
		Exceeded:   exceeded,
		FetchedAt:  fetchedAt,
		Windows: []providers.QuotaWindow{{
			ID: "credits", Total: total, Remaining: remaining, Used: total - remaining,
			Unit: "credits", Exceeded: exceeded,
		}},
	}
}

func parityWorkerQuota(fetchedAt string, total, remaining float64, exceeded bool) *providers.WorkerQuota {
	return &providers.WorkerQuota{
		Total: total, Remaining: remaining, Used: total - remaining,
		Unit: "credits", Exceeded: exceeded, FetchedAt: fetchedAt,
	}
}

func newQuotaParityFixture(t *testing.T, mode string) *quotaParityFixture {
	t.Helper()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "parity-"+mode+".db"))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, nil)
	t.Cleanup(func() {
		_ = manager.Close()
		_ = store.Close()
	})
	account, err := store.Create(context.Background(), accounts.CreateAccount{
		Name: "parity", Provider: "qoder", Region: "cn", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	upstream := &parityQuotaUpstream{}
	registry := providers.NewRegistry()
	fixture := &quotaParityFixture{manager: manager, account: account, upstream: upstream}
	switch mode {
	case "in_process":
		registry.Register(providers.Adapter{ID: "qoder", Prober: upstream})
		manager.pool.Upsert(Item{ID: account.ID, Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess)})
		fixture.fetch = func(ctx context.Context) error {
			return manager.fetchProviderQuotaErr(ctx, account.ID, upstream)
		}
		fixture.source = AccountEventSourceProber
	case "worker":
		registry.Register(providers.Adapter{ID: "qoder", Worker: parityWorkerRuntime{upstream: upstream}})
		manager.pool.Upsert(Item{
			ID: account.ID, Provider: "qoder", Region: "cn",
			Runtime: string(providers.RuntimeChildProcess), URL: "http://worker",
		})
		fixture.fetch = func(ctx context.Context) error {
			return manager.fetchQuota(ctx, account.ID, "http://worker", false)
		}
		fixture.source = AccountEventSourceWorker
	default:
		t.Fatalf("unknown mode %q", mode)
	}
	manager.SetProviders(registry)
	return fixture
}

var quotaParityModes = []string{"in_process", "worker"}

func TestQuotaFetcherParityStatePoolStoreAndRecovery(t *testing.T) {
	for _, mode := range quotaParityModes {
		t.Run(mode, func(t *testing.T) {
			fx := newQuotaParityFixture(t, mode)
			ctx := context.Background()
			virtualNow := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
			fx.manager.AccountState().SetClock(func() time.Time { return virtualNow })
			fetchedAt := virtualNow.Format(time.RFC3339)

			// 1) Positive sample persists and updates the state snapshot with
			// the source/observed_at provenance of the quota observation.
			fx.upstream.set(parityQuotaInfo(fetchedAt, 100, 100, false), parityWorkerQuota(fetchedAt, 100, 100, false), nil)
			if err := fx.fetch(ctx); err != nil {
				t.Fatalf("positive fetch: %v", err)
			}
			stored := storedQuota(t, fx.manager, fx.account.ID)
			if stored == nil || stored.Total != 100 || stored.Remaining != 100 || stored.Unit != "credits" {
				t.Fatalf("stored quota = %+v, want 100/100 credits", stored)
			}
			item, ok := fx.manager.pool.ByID(fx.account.ID)
			if !ok || item.Quota == nil || item.Quota.Remaining != 100 || item.Quota.Total != 100 {
				t.Fatalf("pool quota = %+v ok=%v", item.Quota, ok)
			}
			snap, ok := fx.manager.AccountSnapshot(fx.account.ID)
			if !ok || snap.Quota == nil || snap.Quota.Snapshot == nil || snap.Quota.Snapshot.Remaining != 100 {
				t.Fatalf("state quota snapshot = %+v ok=%v", snap.Quota, ok)
			}
			if snap.Source != fx.source {
				t.Fatalf("state source = %q, want %q", snap.Source, fx.source)
			}
			if !snap.ObservedAt.Equal(virtualNow) {
				t.Fatalf("observed_at = %v, want virtual clock %v", snap.ObservedAt, virtualNow)
			}
			if snap.Quota.Fact == nil || snap.Quota.Fact.Remaining == nil || *snap.Quota.Fact.Remaining != 100 {
				t.Fatalf("quota fact = %+v", snap.Quota.Fact)
			}

			// 2) With a quota cooldown in place the same fetch clears it using
			// the captured cooldown generation. The pool observer then records
			// the cleared cooldown image back into the snapshot.
			fx.manager.pool.MergeQuota(fx.account.ID, &QuotaSnapshot{
				Total: 10, Remaining: 0, Unit: "credits", FetchedAt: fetchedAt,
			})
			markQuotaFailure(fx.manager, fx.account.ID)
			if !quotaCooled(fx.manager, fx.account.ID) {
				t.Fatal("fixture did not cool the account")
			}
			positiveVersion := snap.StateVersion
			if err := fx.fetch(ctx); err != nil {
				t.Fatalf("recovery fetch: %v", err)
			}
			if quotaCooled(fx.manager, fx.account.ID) {
				t.Fatal("positive quota did not clear the quota cooldown")
			}
			snap, ok = fx.manager.AccountSnapshot(fx.account.ID)
			if !ok || snap.Quota == nil || snap.Quota.Snapshot == nil || snap.Quota.Snapshot.Remaining != 100 {
				t.Fatalf("recovered state quota snapshot = %+v ok=%v", snap.Quota, ok)
			}
			if snap.Quota.CooldownGeneration == 0 {
				t.Fatal("quota observation did not carry the captured cooldown generation")
			}
			if snap.StateVersion <= positiveVersion {
				t.Fatalf("state version did not advance across recovery: %d -> %d", positiveVersion, snap.StateVersion)
			}
			if snap.Cooldown == nil || !snap.Cooldown.UpstreamDownUntil.IsZero() {
				t.Fatalf("cooldown facet after recovery = %+v", snap.Cooldown)
			}
			positiveVersion = snap.StateVersion

			// 2) Exhausted sample persists and updates the state snapshot.
			fx.upstream.set(parityQuotaInfo(fetchedAt, 100, 0, true), parityWorkerQuota(fetchedAt, 100, 0, true), nil)
			if err := fx.fetch(ctx); err != nil {
				t.Fatalf("exhausted fetch: %v", err)
			}
			stored = storedQuota(t, fx.manager, fx.account.ID)
			if stored == nil || !stored.Exceeded || stored.Remaining != 0 {
				t.Fatalf("stored exhausted quota = %+v", stored)
			}
			snap, _ = fx.manager.AccountSnapshot(fx.account.ID)
			if snap.Quota == nil || snap.Quota.Snapshot == nil || !snap.Quota.Snapshot.Exceeded || snap.StateVersion <= positiveVersion {
				t.Fatalf("state exhausted snapshot = %+v version=%d", snap.Quota, snap.StateVersion)
			}

			// 3) An unknown all-zero sample is not a fact: it must not overwrite
			// the stored snapshot or bump the state version.
			beforeVersion := snap.StateVersion
			beforeStored := *stored
			fx.upstream.set(&providers.QuotaInfo{ProviderID: "qoder"}, &providers.WorkerQuota{}, nil)
			if err := fx.fetch(ctx); err != nil {
				t.Fatalf("unknown sample fetch: %v", err)
			}
			after := storedQuota(t, fx.manager, fx.account.ID)
			if after == nil || after.Total != beforeStored.Total || after.Remaining != beforeStored.Remaining ||
				after.Exceeded != beforeStored.Exceeded || after.FetchedAt != beforeStored.FetchedAt {
				t.Fatalf("unknown zero overwrote quota: before=%+v after=%+v", beforeStored, after)
			}
			afterSnap, _ := fx.manager.AccountSnapshot(fx.account.ID)
			if afterSnap.StateVersion != beforeVersion {
				t.Fatalf("unknown zero bumped state version: %d -> %d", beforeVersion, afterSnap.StateVersion)
			}

			// 4) Upstream failures surface as QuotaRefreshError without
			// changing the snapshot.
			fx.upstream.set(nil, nil, errors.New("quota endpoint down"))
			err := fx.fetch(ctx)
			var qerr *QuotaRefreshError
			if !errors.As(err, &qerr) {
				t.Fatalf("fetch error = %v, want QuotaRefreshError", err)
			}
			failedSnap, _ := fx.manager.AccountSnapshot(fx.account.ID)
			if failedSnap.StateVersion != afterSnap.StateVersion {
				t.Fatalf("failed fetch changed state version: %d -> %d", afterSnap.StateVersion, failedSnap.StateVersion)
			}
		})
	}
}

func TestQuotaFetcherParityStaleGenerationCannotClearNewerCooldown(t *testing.T) {
	for _, mode := range quotaParityModes {
		t.Run(mode, func(t *testing.T) {
			fx := newQuotaParityFixture(t, mode)
			ctx := context.Background()
			fetchedAt := time.Now().UTC().Format(time.RFC3339)
			fx.manager.pool.MergeQuota(fx.account.ID, &QuotaSnapshot{
				Total: 10, Remaining: 0, Unit: "credits", FetchedAt: fetchedAt,
			})
			markQuotaFailure(fx.manager, fx.account.ID)

			block := make(chan struct{})
			started := make(chan struct{}, 1)
			fx.upstream.setBlock(block, started)
			fx.upstream.set(parityQuotaInfo(fetchedAt, 100, 100, false), parityWorkerQuota(fetchedAt, 100, 100, false), nil)
			done := make(chan error, 1)
			go func() { done <- fx.fetch(ctx) }()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("quota probe did not start")
			}

			// A newer quota failure lands while the older probe is in flight.
			fx.manager.pool.ClearAccountQuotaCooldown(fx.account.ID)
			markQuotaFailure(fx.manager, fx.account.ID)
			close(block)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("probe: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("quota probe did not finish")
			}
			if !quotaCooled(fx.manager, fx.account.ID) {
				t.Fatal("stale probe cleared a newer quota cooldown generation")
			}
			// The positive sample itself is still a valid quota fact.
			if stored := storedQuota(t, fx.manager, fx.account.ID); stored == nil || stored.Remaining != 100 {
				t.Fatalf("positive sample was not persisted: %+v", stored)
			}
		})
	}
}

func TestQuotaFetcherParityGateSerializesAndCancellationSkipsProbe(t *testing.T) {
	for _, mode := range quotaParityModes {
		t.Run(mode, func(t *testing.T) {
			fx := newQuotaParityFixture(t, mode)
			ctx := context.Background()
			fetchedAt := time.Now().UTC().Format(time.RFC3339)
			block := make(chan struct{})
			started := make(chan struct{}, 1)
			fx.upstream.setBlock(block, started)
			fx.upstream.set(parityQuotaInfo(fetchedAt, 100, 100, false), parityWorkerQuota(fetchedAt, 100, 100, false), nil)

			firstDone := make(chan error, 1)
			go func() { firstDone <- fx.fetch(ctx) }()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("first fetch did not start")
			}

			cancelCtx, cancel := context.WithCancel(ctx)
			secondDone := make(chan error, 1)
			go func() { secondDone <- fx.fetch(cancelCtx) }()

			deadline := time.Now().Add(2 * time.Second)
			for {
				fx.manager.quotaFetchMu.Lock()
				gate := fx.manager.quotaFetchGates[fx.account.ID]
				refs := 0
				if gate != nil {
					refs = gate.refs
				}
				fx.manager.quotaFetchMu.Unlock()
				if refs >= 2 {
					break
				}
				if fx.upstream.callCount() > 1 {
					t.Fatal("second fetch bypassed the per-account quota gate")
				}
				if time.Now().After(deadline) {
					t.Fatal("second fetch did not wait on the per-account quota gate")
				}
				time.Sleep(time.Millisecond)
			}
			cancel()
			select {
			case err := <-secondDone:
				var qerr *QuotaRefreshError
				if !errors.As(err, &qerr) {
					t.Fatalf("canceled waiter error = %v, want QuotaRefreshError", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled waiter did not return")
			}
			if calls := fx.upstream.callCount(); calls != 1 {
				t.Fatalf("canceled waiter probed upstream: calls=%d, want 1", calls)
			}
			close(block)
			select {
			case err := <-firstDone:
				if err != nil {
					t.Fatalf("first fetch: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("first fetch did not finish")
			}
			if calls := fx.upstream.callCount(); calls != 1 {
				t.Fatalf("upstream calls = %d, want 1", calls)
			}
			if stored := storedQuota(t, fx.manager, fx.account.ID); stored == nil || stored.Remaining != 100 {
				t.Fatalf("first fetch did not persist: %+v", stored)
			}
		})
	}
}

func TestQuotaFetcherParityErrorSemantics(t *testing.T) {
	for _, mode := range quotaParityModes {
		t.Run(mode, func(t *testing.T) {
			fx := newQuotaParityFixture(t, mode)
			ctx := context.Background()
			fx.upstream.set(nil, nil, errors.New("boom"))
			err := fx.fetch(ctx)
			var qerr *QuotaRefreshError
			if !errors.As(err, &qerr) || qerr.Err == nil {
				t.Fatalf("error = %v, want QuotaRefreshError wrapping boom", err)
			}
			// A nil payload keeps the legacy worker contract: a missing
			// worker response is a QuotaRefreshError wrapping "empty response".
			// The in-process prober treats a nil info as a clean no-op.
			fx.upstream.set(nil, nil, nil)
			err = fx.fetch(ctx)
			if mode == "worker" {
				var emptyErr *QuotaRefreshError
				if !errors.As(err, &emptyErr) || !strings.Contains(emptyErr.Error(), "empty response") {
					t.Fatalf("nil worker payload error = %v, want empty response", err)
				}
			} else if err != nil {
				t.Fatalf("nil prober info error = %v, want nil", err)
			}
			// An unknown all-zero payload is a clean no-op for both sources.
			fx.upstream.set(&providers.QuotaInfo{ProviderID: "qoder"}, &providers.WorkerQuota{}, nil)
			if err := fx.fetch(ctx); err != nil {
				t.Fatalf("unknown zero error = %v, want nil", err)
			}
			if stored := storedQuota(t, fx.manager, fx.account.ID); stored != nil {
				t.Fatalf("unknown zero persisted quota: %+v", stored)
			}
		})
	}
}

func TestQuotaFetcherFuncAdapter(t *testing.T) {
	var got QuotaFetchRequest
	fetcher := QuotaFetcherFunc(func(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error) {
		got = request
		return QuotaFetchResult{Snapshot: smTestQuota(10, 5, "")}, nil
	})
	result, err := fetcher.FetchQuota(context.Background(), QuotaFetchRequest{AccountID: "acc", Publish: true, Version: 7})
	if err != nil || result.Snapshot == nil || result.Snapshot.Remaining != 5 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if got.AccountID != "acc" || !got.Publish || got.Version != 7 {
		t.Fatalf("request = %+v", got)
	}
	var nilFetcher QuotaFetcherFunc
	if _, err := nilFetcher.FetchQuota(context.Background(), QuotaFetchRequest{}); err != nil {
		t.Fatalf("nil fetcher error = %v", err)
	}
}
