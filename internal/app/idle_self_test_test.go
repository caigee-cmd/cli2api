package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func idleProbeTestPool() *executor.Pool {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID:         "acc",
		Provider:   "workbuddy",
		Runtime:    string(providers.RuntimeInProcess),
		Models:     []string{"free"},
		FreeModels: []string{"free"},
		Catalog:    []providers.ModelInfo{{PublicModel: "free", NativeModel: "free", Free: true}},
	})
	return pool
}

func TestIdleSelfTestWaitsForIdleAndRespectsDailyBudget(t *testing.T) {
	pool := idleProbeTestPool()
	cfg := config.Config{
		IdleSelfTestEnabled:   true,
		IdleSelfTestIdleAfter: 10 * time.Minute,
		IdleSelfTestInterval:  time.Hour,
		IdleSelfTestDailyMax:  1,
	}
	s := newIdleSelfTest(cfg, pool, executor.ChatExecutor{})
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	s.probe = func(_ context.Context, candidate executor.IdleProbeCandidate) executor.ProbeAccountResult {
		calls.Add(1)
		return executor.ProbeAccountResult{AccountID: candidate.AccountID, Provider: candidate.Provider, OK: true, Status: 200}
	}

	s.lastRequest.Store(now.Add(-time.Minute).UnixNano())
	if s.runOnce(context.Background(), now) {
		t.Fatal("idle self-test ran before idle threshold")
	}
	s.lastRequest.Store(now.Add(-11 * time.Minute).UnixNano())
	if !s.runOnce(context.Background(), now) {
		t.Fatal("idle self-test did not run after idle threshold")
	}
	if calls.Load() != 1 {
		t.Fatalf("probe calls=%d want 1", calls.Load())
	}
	if s.runOnce(context.Background(), now.Add(2*time.Hour)) {
		t.Fatal("idle self-test exceeded daily budget")
	}
	if calls.Load() != 1 {
		t.Fatalf("probe calls after budget=%d want 1", calls.Load())
	}
	if !s.runOnce(context.Background(), now.Add(24*time.Hour)) {
		t.Fatal("idle self-test did not reset budget on next UTC day")
	}
	if calls.Load() != 2 {
		t.Fatalf("probe calls after next day=%d want 2", calls.Load())
	}
}

func TestIdleSelfTestSkipsWhileRequestInFlight(t *testing.T) {
	pool := idleProbeTestPool()
	if !pool.Acquire("acc") {
		t.Fatal("failed to acquire test slot")
	}
	cfg := config.Config{
		IdleSelfTestEnabled:   true,
		IdleSelfTestIdleAfter: time.Minute,
		IdleSelfTestInterval:  time.Minute,
		IdleSelfTestDailyMax:  2,
	}
	s := newIdleSelfTest(cfg, pool, executor.ChatExecutor{})
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s.lastRequest.Store(now.Add(-2 * time.Minute).UnixNano())
	called := false
	s.probe = func(context.Context, executor.IdleProbeCandidate) executor.ProbeAccountResult {
		called = true
		return executor.ProbeAccountResult{OK: true}
	}
	if s.runOnce(context.Background(), now) {
		t.Fatal("idle self-test ran while a live request was in flight")
	}
	pool.Release("acc")
	if !s.runOnce(context.Background(), now) {
		t.Fatal("idle self-test did not run after in-flight request finished")
	}
	if !called {
		t.Fatal("probe callback was not called")
	}
}

func TestNextIdleCandidateRotatesAndWraps(t *testing.T) {
	candidates := []executor.IdleProbeCandidate{
		{Key: "a"}, {Key: "b"}, {Key: "c"},
	}
	got, ok := nextIdleCandidate(candidates, "a")
	if !ok || got.Key != "b" {
		t.Fatalf("after a got %q ok=%v, want b", got.Key, ok)
	}
	got, ok = nextIdleCandidate(candidates, "c")
	if !ok || got.Key != "a" {
		t.Fatalf("after c got %q ok=%v, want a", got.Key, ok)
	}
	got, ok = nextIdleCandidate(candidates, "missing")
	if !ok || got.Key != "a" {
		t.Fatalf("unknown last key got %q ok=%v, want a", got.Key, ok)
	}
}
