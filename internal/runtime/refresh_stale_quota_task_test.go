package runtime

// refresh_stale_quota_task_test.go - behavior tests and benchmarks for the
// background stale-quota sweep (startStaleQuotaSweep / refreshStaleQuota).
//
// What is covered:
//   - The maintenance step returns immediately while a slow upstream quota
//     call is outstanding, so the next health check is not delayed.
//   - Single flight: a second start while a sweep is in flight is skipped.
//   - Cancellation: cancelling the sweep context aborts the in-flight probe and
//     no further account is probed.
//   - Shutdown: Close waits for the in-flight sweep, and a start after Close is
//     dropped instead of running against a closing store.
//   - Fencing: a slow sweep sample cannot overwrite a newer quota observation.
//   - The synchronous scan keeps its existing semantics (fresh snapshots are
//     skipped, every stale account is visited, the ladder is pruned).
//   - Benchmarks measure the per-pass cost of the scan itself.

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// ----- helpers ---------------------------------------------------------------

// countingProber answers quota probes immediately and counts calls atomically.
type countingProber struct {
	calls    atomic.Int64
	exceeded bool
	sleep    time.Duration // simulates a slow upstream probe
}

func (p *countingProber) Probe(_ context.Context, _ string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

func (p *countingProber) Quota(ctx context.Context, _ string) (*providers.QuotaInfo, error) {
	p.calls.Add(1)
	if p.sleep > 0 {
		select {
		case <-time.After(p.sleep):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	remaining := 0.0
	if !p.exceeded {
		remaining = 900.0
	}
	return &providers.QuotaInfo{
		Used:      100,
		Total:     1000,
		Remaining: remaining,
		Exceeded:  p.exceeded,
		Unit:      "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// gatedProber blocks every quota probe until release is closed (or the probe
// context ends), and signals entry on started. It makes a slow upstream call
// fully controllable instead of relying on sleeps.
type gatedProber struct {
	calls    atomic.Int64
	started  chan struct{}
	release  chan struct{}
	exceeded bool
}

func (p *gatedProber) Probe(_ context.Context, _ string) (providers.AccountHealth, error) {
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

func (p *gatedProber) Quota(ctx context.Context, _ string) (*providers.QuotaInfo, error) {
	p.calls.Add(1)
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	remaining := 0.0
	if !p.exceeded {
		remaining = 900.0
	}
	return &providers.QuotaInfo{
		Used:      100,
		Total:     1000,
		Remaining: remaining,
		Exceeded:  p.exceeded,
		Unit:      "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func newStaleScanManager(t *testing.T, prober providers.AccountProber, n int) (*Manager, []string) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "quota_task.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Prober: prober})

	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, &noopStarter{})
	manager.SetProviders(registry)
	t.Cleanup(func() { _ = manager.Close() })

	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		acct, err := store.Create(ctx, accounts.CreateAccount{
			Name: "acct", Provider: "workbuddy", Region: "cn", Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		manager.Pool().Upsert(executor.Item{
			ID:       acct.ID,
			Provider: "workbuddy",
			Runtime:  "in_process",
		})
		ids = append(ids, acct.ID)
	}
	return manager, ids
}

// agedExceededQuotaForTask returns an Exceeded snapshot whose FetchedAt is
// exactly age old. Unique name: quota_backoff_test.go declares its own.
func agedExceededQuotaForTask(age time.Duration) *accounts.QuotaSnapshot {
	return &accounts.QuotaSnapshot{
		Used:      100,
		Total:     100,
		Remaining: 0,
		Exceeded:  true,
		Unit:      "credits",
		FetchedAt: time.Now().UTC().Add(-age).Format(time.RFC3339),
	}
}

// waitSweepIdle waits until no background stale-quota sweep is in flight.
func waitSweepIdle(t *testing.T, manager *Manager, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !manager.staleQuotaSweepActive() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("stale-quota sweep still running after %v", timeout)
}

// ----- background sweep -------------------------------------------------------

// TestStaleQuotaSweepDoesNotDelayNextHealthCheck is the regression for the
// fourth-batch acceptance item: a slow per-account quota refresh must not
// delay the maintenance loop's next health check. Before the change the sweep
// ran inline on the loop goroutine, so the health-check step only started after
// the upstream call returned (measured at 2.009s for one blocked account).
func TestStaleQuotaSweepDoesNotDelayNextHealthCheck(t *testing.T) {
	prober := &gatedProber{started: make(chan struct{}, 1), release: make(chan struct{}), exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	manager.Pool().MergeQuota(ids[0], agedExceededQuotaForTask(10*time.Minute))

	tickStart := time.Now()
	if !manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("startStaleQuotaSweep refused to start a sweep")
	}
	// The sweep step must return before the slow probe completes.
	stepElapsed := time.Since(tickStart)
	if stepElapsed > 200*time.Millisecond {
		t.Fatalf("maintenance step blocked for %v; it must return while the sweep runs in the background", stepElapsed)
	}

	// The probe is now in flight; the "next health check" runs immediately.
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("quota probe never started")
	}
	healthCheckAt := time.Since(tickStart)
	if healthCheckAt > 500*time.Millisecond {
		t.Fatalf("next health check ran %v after tick start; the slow sweep still delays it", healthCheckAt)
	}
	if !manager.staleQuotaSweepActive() {
		t.Fatal("sweep reported idle while its probe is still blocked")
	}

	close(prober.release)
	waitSweepIdle(t, manager, 2*time.Second)
	if calls := prober.calls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 probe, got %d", calls)
	}
}

// TestStaleQuotaSweepSingleFlight verifies that a second start while a sweep is
// still running is skipped, so two passes can never overlap and fight over the
// per-account probe ladder.
func TestStaleQuotaSweepSingleFlight(t *testing.T) {
	prober := &gatedProber{started: make(chan struct{}, 1), release: make(chan struct{}), exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	manager.Pool().MergeQuota(ids[0], agedExceededQuotaForTask(10*time.Minute))

	if !manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("first sweep did not start")
	}
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("quota probe never started")
	}
	if manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("second sweep started while the first is still in flight")
	}
	if calls := prober.calls.Load(); calls != 1 {
		t.Fatalf("overlapping sweep issued extra probes: %d", calls)
	}

	close(prober.release)
	waitSweepIdle(t, manager, 2*time.Second)

	// A fresh start is admitted again once the previous pass finished.
	if !manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("sweep did not restart after the previous pass finished")
	}
	waitSweepIdle(t, manager, 2*time.Second)
}

// TestStaleQuotaSweepCancelStopsScan verifies that cancelling the sweep context
// aborts the in-flight probe and stops the pass: the remaining accounts are
// never probed.
func TestStaleQuotaSweepCancelStopsScan(t *testing.T) {
	prober := &gatedProber{started: make(chan struct{}, 1), release: make(chan struct{}), exceeded: true}
	const total = 3
	manager, ids := newStaleScanManager(t, prober, total)
	for _, id := range ids {
		manager.Pool().MergeQuota(id, agedExceededQuotaForTask(10*time.Minute))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !manager.startStaleQuotaSweep(ctx) {
		t.Fatal("sweep did not start")
	}
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("quota probe never started")
	}

	cancel()
	waitSweepIdle(t, manager, 2*time.Second)
	if calls := prober.calls.Load(); calls != 1 {
		t.Fatalf("cancelled sweep kept probing: %d probes for %d accounts", calls, total)
	}
}

// TestStaleQuotaSweepCloseWaitsAndRejectsNewSweeps verifies the shutdown
// contract: Close waits for the in-flight sweep (bgWG fence) and a start that
// arrives after Close is dropped instead of running against a closing store.
func TestStaleQuotaSweepCloseWaitsAndRejectsNewSweeps(t *testing.T) {
	prober := &gatedProber{started: make(chan struct{}, 1), release: make(chan struct{}), exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	manager.Pool().MergeQuota(ids[0], agedExceededQuotaForTask(10*time.Minute))

	if !manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("sweep did not start")
	}
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("quota probe never started")
	}

	closed := make(chan error, 1)
	go func() { closed <- manager.Close() }()

	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) while the sweep was still in flight", err)
	case <-time.After(300 * time.Millisecond):
	}

	close(prober.release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the sweep finished")
	}

	if manager.startStaleQuotaSweep(context.Background()) {
		t.Fatal("a sweep started after Close")
	}
}

// TestStaleQuotaSweepDoesNotOverwriteNewerQuota verifies the fencing rule: the
// sweep captured its observation version before its slow upstream call, so a
// newer quota observation published while it was in flight wins and the slow
// sample is dropped.
func TestStaleQuotaSweepDoesNotOverwriteNewerQuota(t *testing.T) {
	prober := &gatedProber{started: make(chan struct{}, 1), release: make(chan struct{}), exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	id := ids[0]
	ctx := context.Background()
	manager.Pool().MergeQuota(id, agedExceededQuotaForTask(10*time.Minute))

	if !manager.startStaleQuotaSweep(ctx) {
		t.Fatal("sweep did not start")
	}
	select {
	case <-prober.started:
	case <-time.After(2 * time.Second):
		t.Fatal("quota probe never started")
	}

	// A newer observation from another path (console refresh, FEFO refresh)
	// lands while the sweep's probe is still blocked.
	newer := &accounts.QuotaSnapshot{
		Used: 100, Total: 1000, Remaining: 900, Unit: "credits",
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}
	version := manager.nextAccountObservation(id, AccountEventQuota)
	if !manager.persistQuotaEvent(ctx, id, newer, quotaEventOptions{
		version: version,
		source:  AccountEventSourceProber,
		info: &providers.QuotaInfo{
			Used: 100, Total: 1000, Remaining: 900, Unit: "credits",
			FetchedAt: newer.FetchedAt,
		},
	}) {
		t.Fatal("newer quota observation was rejected")
	}

	close(prober.release)
	waitSweepIdle(t, manager, 2*time.Second)

	item, ok := manager.Pool().ByID(id)
	if !ok || item.Quota == nil {
		t.Fatalf("pool quota missing after sweep: ok=%v", ok)
	}
	if item.Quota.Remaining != 900 || item.Quota.Exceeded {
		t.Fatalf("slow sweep sample overwrote the newer quota: remaining=%v exceeded=%v",
			item.Quota.Remaining, item.Quota.Exceeded)
	}
}

// ----- synchronous scan semantics --------------------------------------------

// TestRefreshStaleQuotaSkipsFreshSnapshot verifies the scan itself: after a
// probe writes a fresh snapshot, the next pass does not probe again.
func TestRefreshStaleQuotaSkipsFreshSnapshot(t *testing.T) {
	prober := &countingProber{exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	id := ids[0]
	ctx := context.Background()

	manager.Pool().MergeQuota(id, agedExceededQuotaForTask(10*time.Minute))
	manager.refreshStaleQuota(ctx)
	if calls := prober.calls.Load(); calls != 1 {
		t.Fatalf("first sweep: expected 1 probe, got %d", calls)
	}

	manager.refreshStaleQuota(ctx)
	if calls := prober.calls.Load(); calls != 1 {
		t.Fatalf("second sweep probed a fresh snapshot: %d probes", calls)
	}
}

// TestRefreshStaleQuotaPrunesLadderForRemovedAccount verifies that the
// per-account backoff ladder is pruned once an account leaves the pool. The
// level is bumped first, so a no-op assertion cannot pass by accident.
func TestRefreshStaleQuotaPrunesLadderForRemovedAccount(t *testing.T) {
	prober := &countingProber{exceeded: true}
	manager, ids := newStaleScanManager(t, prober, 1)
	id := ids[0]

	manager.bumpQuotaProbeLevel(id)
	manager.bumpQuotaProbeLevel(id)
	if level := manager.quotaProbeLevel(id); level != 2 {
		t.Fatalf("setup: probe level = %d, want 2", level)
	}

	manager.Pool().Remove(id)
	manager.refreshStaleQuota(context.Background())
	if level := manager.quotaProbeLevel(id); level != 0 {
		t.Fatalf("probe level should be pruned for a removed account, got %d", level)
	}
}

// TestRefreshStaleQuotaMultiAccountScan ensures the scan visits every stale
// account in the pool exactly once.
func TestRefreshStaleQuotaMultiAccountScan(t *testing.T) {
	prober := &countingProber{exceeded: true}
	const n = 5
	manager, ids := newStaleScanManager(t, prober, n)
	ctx := context.Background()

	for _, id := range ids {
		manager.Pool().MergeQuota(id, agedExceededQuotaForTask(10*time.Minute))
	}
	manager.refreshStaleQuota(ctx)
	if calls := prober.calls.Load(); calls != int64(n) {
		t.Fatalf("expected %d probes (one per account), got %d", n, calls)
	}
}

// ----- benchmarks ------------------------------------------------------------

// BenchmarkRefreshStaleQuotaScan1 measures one scan over a single account.
func BenchmarkRefreshStaleQuotaScan1(b *testing.B) {
	benchmarkRefreshStaleQuotaScan(b, 1)
}

// BenchmarkRefreshStaleQuotaScan10 measures one scan over 10 accounts.
func BenchmarkRefreshStaleQuotaScan10(b *testing.B) {
	benchmarkRefreshStaleQuotaScan(b, 10)
}

// BenchmarkRefreshStaleQuotaScan50 measures one scan over 50 accounts.
func BenchmarkRefreshStaleQuotaScan50(b *testing.B) {
	benchmarkRefreshStaleQuotaScan(b, 50)
}

// BenchmarkStartStaleQuotaSweepLaunch measures what the maintenance loop pays
// per sweep tick: it must stay flat regardless of how slow the upstream is.
func BenchmarkStartStaleQuotaSweepLaunch(b *testing.B) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(b.TempDir(), "bench_launch.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()

	prober := &countingProber{exceeded: true}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Prober: prober})
	manager := NewManager(ManagerConfig{DataDir: b.TempDir()}, store, &noopStarter{})
	manager.SetProviders(registry)
	b.Cleanup(func() { _ = manager.Close() })

	acct, err := store.Create(ctx, accounts.CreateAccount{
		Name: "b", Provider: "workbuddy", Region: "cn", Enabled: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	manager.Pool().Upsert(executor.Item{ID: acct.ID, Provider: "workbuddy", Runtime: "in_process"})
	manager.Pool().MergeQuota(acct.ID, agedExceededQuotaForTask(10*time.Minute))

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if !manager.startStaleQuotaSweep(ctx) {
			b.Fatal("sweep did not start")
		}
		// Only the launch is timed: that is what the maintenance loop pays.
		b.StopTimer()
		for manager.staleQuotaSweepActive() {
			time.Sleep(time.Millisecond)
		}
		b.StartTimer()
	}
}

func benchmarkRefreshStaleQuotaScan(b *testing.B, n int) {
	b.Helper()
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(b.TempDir(), "bench_quota.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()

	prober := &countingProber{exceeded: true}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Prober: prober})
	manager := NewManager(ManagerConfig{DataDir: b.TempDir()}, store, &noopStarter{})
	manager.SetProviders(registry)
	b.Cleanup(func() { _ = manager.Close() })

	for i := 0; i < n; i++ {
		acct, err := store.Create(ctx, accounts.CreateAccount{
			Name: "b", Provider: "workbuddy", Region: "cn", Enabled: true,
		})
		if err != nil {
			b.Fatal(err)
		}
		manager.Pool().Upsert(executor.Item{
			ID: acct.ID, Provider: "workbuddy", Runtime: "in_process",
		})
		manager.Pool().MergeQuota(acct.ID, agedExceededQuotaForTask(10*time.Minute))
	}

	// Collect the IDs once: Pool.ForEach holds the pool lock, so merging a
	// snapshot from inside the callback deadlocks on the same lock.
	ids := make([]string, 0, n)
	manager.Pool().ForEach(func(item Item) bool {
		ids = append(ids, item.ID)
		return true
	})

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		// Refresh the stale snapshot before each scan so every pass probes.
		for _, id := range ids {
			manager.Pool().MergeQuota(id, agedExceededQuotaForTask(10*time.Minute))
		}
		manager.refreshStaleQuota(ctx)
	}
}
