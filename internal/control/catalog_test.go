package control

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestCatalogProjectsFromSnapshotAndMemoizesByGeneration(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(1)
	pool := []AccountModelAllow{{
		AccountID: "acc",
		Provider:  "workbuddy",
		Region:    "cn",
		Catalog:   []providers.ModelInfo{{PublicModel: "glm-5.3", NativeModel: "glm-5.3"}},
	}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		nil,
		func() uint64 { return gen.Load() },
	)
	first, err := catalog.Get(false, "acc", CatalogModeMerge)
	if err != nil || len(first) != 1 {
		t.Fatalf("first=%v err=%v", first, err)
	}
	if catalog.CachedCount("acc", CatalogModeMerge) != 1 {
		t.Fatalf("cached count=%d", catalog.CachedCount("acc", CatalogModeMerge))
	}
	regional, err := catalog.Get(false, "acc", CatalogModeExpand)
	if err != nil || len(regional) != 1 {
		t.Fatalf("regional=%v err=%v", regional, err)
	}
	if region, _ := regional[0]["region"].(string); region != "cn" {
		t.Fatalf("region=%v", regional[0]["region"])
	}
	gen.Add(1)
	if catalog.CachedCount("acc", CatalogModeMerge) != 0 {
		t.Fatal("memo should miss after generation bump")
	}
}

func TestCatalogWarmProjectionFollowsPoolMembership(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "cn", Provider: "workbuddy", Region: "cn", Catalog: []providers.ModelInfo{{
		PublicModel: "m", Capabilities: providers.ModelCapabilities{ReasoningOptionValues: []string{"high"}},
	}}})
	snapshots := 0
	catalog := NewCatalog(func() []AccountModelAllow {
		snapshots++
		return AccountModelAllowsFromPool(pool)
	}, nil, pool.CatalogGeneration)
	t.Cleanup(catalog.Stop)
	get := func() []map[string]any {
		t.Helper()
		got, err := catalog.Get(false, "", CatalogModeMerge)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	first := get()
	first[0]["regions"].([]string)[0] = "changed"
	first[0]["reasoning_option_values"].([]string)[0] = "changed"
	warm := get()
	if snapshots != 1 || warm[0]["regions"].([]string)[0] != "cn" || warm[0]["reasoning_option_values"].([]string)[0] != "high" {
		t.Fatalf("warm projection=%v snapshots=%d", warm, snapshots)
	}
	if got, err := catalog.Get(false, "*", CatalogModeMerge); err == nil {
		t.Fatalf("unknown account matched the merged projection: %v", got)
	}
	pool.Upsert(executor.Item{ID: "global", Provider: "workbuddy", Region: "global", Models: []string{"new"}})
	if got := get(); len(got) != 2 {
		t.Fatalf("new account missing from projection: %v", got)
	}
	pool.Remove("cn")
	if got := get(); len(got) != 1 || got[0]["id"] != "new" {
		t.Fatalf("removed account still in projection: %v", got)
	}
}

func TestCatalogWarmProjectionSchedulesRefreshWhenItAges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := executor.NewPool(nil, nil)
		pool.Upsert(executor.Item{ID: "acc", Provider: "workbuddy", Region: "cn", Models: []string{"old"}, ModelsAt: time.Now()})
		refreshes := make(chan []string, 1)
		catalog := NewCatalog(func() []AccountModelAllow { return AccountModelAllowsFromPool(pool) },
			func(_ context.Context, ids []string, force bool) error {
				if force {
					t.Error("expired memo forced an upstream refresh")
				}
				pool.MergeCatalog("acc", []providers.ModelInfo{{PublicModel: "new"}}, "", "")
				refreshes <- ids
				return nil
			}, pool.CatalogGeneration)
		defer catalog.Stop()
		catalog.L0TTL = time.Minute
		if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(refreshes) != 0 {
			t.Fatal("fresh entry scheduled a refresh")
		}
		time.Sleep(time.Minute)
		stale, err := catalog.Get(false, "", CatalogModeMerge)
		if err != nil || len(stale) != 1 || stale[0]["id"] != "old" {
			t.Fatalf("aged read=%v err=%v", stale, err)
		}
		synctest.Wait()
		select {
		case ids := <-refreshes:
			if len(ids) != 1 || ids[0] != "acc" {
				t.Fatalf("refreshed accounts=%v", ids)
			}
		default:
			t.Fatal("aged projection did not schedule a refresh")
		}
		current, err := catalog.Get(false, "", CatalogModeMerge)
		if err != nil || len(current) != 1 || current[0]["id"] != "new" {
			t.Fatalf("refreshed read=%v err=%v", current, err)
		}
	})
}

func TestCatalogUnknownAccountErrors(t *testing.T) {
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{AccountID: "real", Provider: "qoder", Region: "global", Models: []string{"a"}}}
		},
		nil,
		func() uint64 { return 1 },
	)
	_, err := catalog.Get(false, "missing", CatalogModeMerge)
	if err == nil || err.Error() != "account missing not found" {
		t.Fatalf("err=%v", err)
	}
}

func TestCatalogRefreshCallsL0(t *testing.T) {
	var refreshed []string
	forced := false
	pool := []AccountModelAllow{{AccountID: "a", Provider: "qoder", Region: "cn", Models: []string{"m1"}}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, force bool) error {
			refreshed = append(refreshed, ids...)
			forced = force
			return nil
		},
		func() uint64 { return 1 },
	)
	if _, err := catalog.Get(true, "a", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if len(refreshed) != 1 || refreshed[0] != "a" {
		t.Fatalf("refreshed=%v", refreshed)
	}
	if !forced {
		t.Fatal("manual refresh must force the account past automatic backoff")
	}
}

func TestCatalogBackgroundRefresherWaitsForInterval(t *testing.T) {
	called := make(chan bool, 1)
	catalog := NewCatalog(
		func() []AccountModelAllow { return nil },
		func(_ context.Context, _ []string, force bool) error {
			called <- force
			return nil
		},
		func() uint64 { return 1 },
	)
	catalog.Interval = time.Hour
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		catalog.RunRefresher(stop)
		close(done)
	}()
	select {
	case force := <-called:
		t.Fatalf("background refresher fired immediately (force=%v); startup owns the first fill", force)
	case <-time.After(50 * time.Millisecond):
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("background refresher did not stop")
	}
}

func TestCatalogLazyPoolGetDoesNotBlockOnMissingL0(t *testing.T) {
	started := make(chan []string, 1)
	release := make(chan struct{})
	pool := []AccountModelAllow{
		{AccountID: "ready", Provider: "qoder", Region: "global", Catalog: []providers.ModelInfo{{PublicModel: "a", NativeModel: "a"}}, ModelsAt: time.Now()},
		{AccountID: "slow", Provider: "custom", Region: "global"},
	}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, _ bool) error {
			started <- append([]string(nil), ids...)
			<-release
			return nil
		},
		func() uint64 { return 1 },
	)

	done := make(chan []map[string]any, 1)
	go func() {
		models, err := catalog.Get(false, "", CatalogModeMerge)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		done <- models
	}()

	select {
	case ids := <-started:
		if len(ids) != 1 || ids[0] != "slow" {
			t.Fatalf("background refresh ids=%v, want only slow", ids)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected background refresh of the missing account")
	}

	select {
	case models := <-done:
		if len(models) != 1 {
			t.Fatalf("pool Get must return ready L0 without waiting, got %d", len(models))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pool Get blocked on the slow account")
	}
	close(release)
}

func TestCatalogAccountGetSchedulesAgedL0WithoutBlocking(t *testing.T) {
	started := make(chan []string, 1)
	release := make(chan struct{})
	pool := []AccountModelAllow{
		{AccountID: "aged", Provider: "qoder", Region: "global", Models: []string{"old"}, ModelsAt: time.Now().Add(-10 * time.Minute)},
	}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, _ bool) error {
			started <- append([]string(nil), ids...)
			<-release
			return nil
		},
		func() uint64 { return 1 },
	)
	done := make(chan []map[string]any, 1)
	go func() {
		models, err := catalog.Get(false, "aged", CatalogModeMerge)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		done <- models
	}()
	select {
	case ids := <-started:
		if len(ids) != 1 || ids[0] != "aged" {
			t.Fatalf("background refresh ids=%v, want only aged", ids)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected background refresh of the aged account")
	}
	select {
	case models := <-done:
		if len(models) != 1 {
			t.Fatalf("account Get must return cached projection immediately, got %d models", len(models))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("account Get blocked on a slow catalog refresh")
	}
	if status := catalog.Status(); !status.Refreshing {
		t.Fatal("status must report refreshing while account background fill is in flight")
	}
	close(release)
}

func TestCatalogAccountGetSchedulesPopulatedLegacyL0WithoutTimestamp(t *testing.T) {
	type refreshCall struct {
		ids   []string
		force bool
	}
	started := make(chan refreshCall, 1)
	release := make(chan struct{})
	pool := []AccountModelAllow{{
		AccountID: "legacy", Provider: "qoder", Region: "global",
		Catalog: []providers.ModelInfo{{PublicModel: "legacy-model", NativeModel: "legacy-model"}},
		Models:  []string{"legacy-model"},
	}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, force bool) error {
			started <- refreshCall{ids: append([]string(nil), ids...), force: force}
			<-release
			return nil
		},
		func() uint64 { return 1 },
	)
	defer close(release)

	done := make(chan []map[string]any, 1)
	go func() {
		models, err := catalog.Get(false, "legacy", CatalogModeMerge)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		done <- models
	}()

	select {
	case call := <-started:
		if len(call.ids) != 1 || call.ids[0] != "legacy" || call.force {
			t.Fatalf("background refresh = %+v, want only legacy with force=false", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected background refresh for a populated L0 without a timestamp")
	}
	select {
	case models := <-done:
		if len(models) != 1 || models[0]["id"] != "legacy-model" {
			t.Fatalf("account Get should return the cached legacy projection, got %#v", models)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("account Get blocked on the background catalog refresh")
	}
	if status := catalog.Status(); !status.Refreshing {
		t.Fatal("status must report refreshing while the legacy catalog fill is in flight")
	}
}

func TestCatalogAccountGetMissingL0FailsInBackgroundWithoutBlocking(t *testing.T) {
	var calls atomic.Int32
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{AccountID: "empty", Provider: "custom", Region: "global"}}
		},
		func(context.Context, []string, bool) error {
			calls.Add(1)
			return errors.New("upstream models unavailable")
		},
		func() uint64 { return 1 },
	)
	models, err := catalog.Get(false, "empty", CatalogModeMerge)
	if err != nil {
		t.Fatalf("first account read blocked on or surfaced the background refresh error: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("missing L0 must project an empty current list, got %d", len(models))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		status := catalog.Status()
		if status.LastError == "upstream models unavailable" && !status.Refreshing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background refresh error did not surface: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("first background refresh calls=%d, want 1", calls.Load())
	}
	if _, err := catalog.Get(false, "empty", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("failed missing L0 bypassed retry backoff: calls=%d", calls.Load())
	}
}

func TestCatalogPoolGetRefreshesStaleL0WithoutBlocking(t *testing.T) {
	started := make(chan []string, 1)
	release := make(chan struct{})
	pool := []AccountModelAllow{
		{AccountID: "fresh", Provider: "qoder", Region: "global", Models: []string{"fresh"}, ModelsAt: time.Now()},
		{AccountID: "stale", Provider: "qoder", Region: "global", Models: []string{"old"}, ModelsAt: time.Now().Add(-10 * time.Minute)},
	}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, _ bool) error {
			started <- append([]string(nil), ids...)
			<-release
			return nil
		},
		func() uint64 { return 1 },
	)
	done := make(chan []map[string]any, 1)
	go func() {
		models, err := catalog.Get(false, "", CatalogModeMerge)
		if err != nil {
			t.Errorf("Get: %v", err)
		}
		done <- models
	}()
	select {
	case ids := <-started:
		if len(ids) != 1 || ids[0] != "stale" {
			t.Fatalf("background refresh ids=%v, want only stale", ids)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected background refresh of the stale account")
	}
	select {
	case models := <-done:
		if len(models) != 2 {
			t.Fatalf("pool Get must return current projection immediately, got %d models", len(models))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pool Get blocked on a stale catalog refresh")
	}
	close(release)
}

func TestCatalogForceRefreshAllPassesEmptyIDs(t *testing.T) {
	called := false
	var got []string
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{AccountID: "a", Provider: "qoder", Region: "global", Models: []string{"m"}}}
		},
		func(_ context.Context, ids []string, _ bool) error {
			called = true
			got = ids
			return nil
		},
		func() uint64 { return 1 },
	)
	if _, err := catalog.Get(true, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if !called || got != nil {
		t.Fatalf("force pool refresh called=%v ids=%v, want empty-ID all-accounts contract", called, got)
	}
}

func TestCatalogBackgroundFillDeduplicatesAndReportsRefreshing(t *testing.T) {
	started := make(chan []string, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	pool := []AccountModelAllow{{AccountID: "slow", Provider: "custom", Region: "global"}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string, _ bool) error {
			calls.Add(1)
			started <- append([]string(nil), ids...)
			<-release
			return nil
		},
		func() uint64 { return 1 },
	)
	for i := 0; i < 3; i++ {
		if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case ids := <-started:
		if len(ids) != 1 || ids[0] != "slow" {
			t.Fatalf("background refresh ids=%v, want only slow", ids)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected background fill")
	}
	// Repeated pool reads while the fill is in flight must not stack another.
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("background fills = %d, want 1", got)
	}
	if status := catalog.Status(); !status.Refreshing {
		t.Fatal("status must report refreshing while background fill is in flight")
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for catalog.Status().Refreshing && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if catalog.Status().Refreshing {
		t.Fatal("status still refreshing after background fill finished")
	}
}

func TestCatalogBackgroundFillBacksOffThenManualRefreshClears(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	done := make(chan struct{}, 8)
	pool := []AccountModelAllow{{AccountID: "bad", Provider: "custom", Region: "global"}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, _ []string, _ bool) error {
			calls.Add(1)
			done <- struct{}{}
			if fail.Load() {
				return errors.New("boom")
			}
			return nil
		},
		func() uint64 { return 1 },
	)
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected background fill")
	}
	deadline := time.Now().Add(2 * time.Second)
	for catalog.Status().Refreshing && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if catalog.Status().Refreshing {
		t.Fatal("background fill did not settle")
	}

	// Automatic pool reads stay quiet during the failure cooldown.
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("automatic fill retried during cooldown")
	case <-time.After(100 * time.Millisecond):
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}

	// Manual refresh=1 succeeds and clears the backoff for future automatic fills.
	fail.Store(false)
	if _, err := catalog.Get(true, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after manual refresh = %d, want 2", got)
	}
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected automatic fill after manual refresh cleared the cooldown")
	}
}

func TestCatalogMemoUsesGenerationBeforeSnapshot(t *testing.T) {
	var generation atomic.Uint64
	generation.Store(1)
	catalog := NewCatalog(
		func() []AccountModelAllow {
			// A concurrent L0 merge lands right after this snapshot is copied:
			// the returned list is from the old generation.
			generation.Add(1)
			return []AccountModelAllow{{AccountID: "a", Provider: "qoder", Region: "global", Models: []string{"old"}}}
		},
		nil,
		generation.Load,
	)
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if n := catalog.CachedCount("", CatalogModeMerge); n != 0 {
		t.Fatalf("stale projection memoized under newer generation (count=%d)", n)
	}
}

func TestCatalogModelContextWindowsUsesMemoIndex(t *testing.T) {
	pool := []AccountModelAllow{{
		AccountID: "acc",
		Provider:  "qoder",
		Region:    "global",
		Catalog: []providers.ModelInfo{{
			PublicModel: "glm-5.3", NativeModel: "glm-5.3",
			Capabilities: providers.ModelCapabilities{ContextWindow: 128000, ContextWindowMax: 256000},
		}},
	}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		nil,
		func() uint64 { return 1 },
	)
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	dev, max, ok := catalog.ModelContextWindows("glm-5.3")
	if !ok || dev != 128000 || max != 256000 {
		t.Fatalf("windows=%d/%d ok=%v", dev, max, ok)
	}
	if _, _, ok := catalog.ModelContextWindows("missing"); ok {
		t.Fatal("unknown model must miss without inventing a window")
	}
	// Warm-memo miss must not rebuild: bump generation so the index is stale,
	// then a cold Get should refresh and serve again.
	catalog.Invalidate()
	dev, max, ok = catalog.ModelContextWindows("glm-5.3")
	if !ok || dev != 128000 || max != 256000 {
		t.Fatalf("after invalidate windows=%d/%d ok=%v", dev, max, ok)
	}
}
