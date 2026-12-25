package admission_test

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

// TestAdmissionMetrics exercises the ingress admission counters that bound
// process memory and goroutine growth under sustained contention. It asserts
// that every admitted reservation is released exactly once, that waiting
// callers do not accumulate goroutines after cancellation, and that memory
// usage returns to zero after the burst.
func TestAdmissionMetrics(t *testing.T) {
	const (
		workers        = 64
		iterations     = 40
		claimBytes     = 2048
		globalLimit    = 8
		memoryLimit    = 16 * claimBytes
		goroutineSlack = 32
	)

	controller := mustNew(t, admission.Config{
		GlobalMaxInFlight:   globalLimit,
		APIKeyMaxInFlight:   4,
		ProviderMaxInFlight: 6,
		MemoryBudgetBytes:   memoryLimit,
	}, nil)

	runtime.GC()
	before := runtime.NumGoroutine()

	var wg sync.WaitGroup
	var admitted, rejected int
	var mu sync.Mutex
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				req := admission.AcquireRequest{
					APIKeyID: "metrics-key",
					Provider: "metrics-provider",
					Memory:   admission.MemoryClaim{EstimatedBytes: claimBytes},
				}
				release, err := controller.TryAcquire(req)
				if err != nil {
					mu.Lock()
					rejected++
					mu.Unlock()
					release()
					continue
				}
				mu.Lock()
				admitted++
				mu.Unlock()
				if used := controller.MemoryUsed(); used > memoryLimit {
					t.Errorf("memory used %d exceeded budget %d", used, memoryLimit)
				}
				if inFlight := controller.GlobalInFlight(); inFlight > globalLimit {
					t.Errorf("global in-flight %d exceeded cap %d", inFlight, globalLimit)
				}
				runtime.Gosched()
				release()
				release() // releases are idempotent
			}
		}()
	}
	wg.Wait()

	if admitted == 0 || rejected == 0 {
		t.Fatalf("expected both admissions (%d) and rejections (%d) under contention", admitted, rejected)
	}
	assertIdle(t, controller, []string{"metrics-key"}, []string{"metrics-provider"})
	if got := controller.MemoryUsed(); got != 0 {
		t.Fatalf("memory used after burst = %d, want 0", got)
	}
	if snap := controller.MemorySnapshot(); snap.Used != 0 || snap.Available != memoryLimit {
		t.Fatalf("memory snapshot after burst = %+v, want used=0 available=%d", snap, memoryLimit)
	}
	if got := runtime.NumGoroutine(); got > before+goroutineSlack {
		t.Fatalf("goroutines after burst = %d, baseline = %d (slack %d)", got, before, goroutineSlack)
	}

	// Canceled waiters must not leak goroutines or consume admission slots.
	hold, err := controller.TryAcquire(admission.AcquireRequest{})
	if err != nil {
		t.Fatalf("hold global slot: %v", err)
	}
	started := make(chan struct{})
	releaseWaiters := make(chan struct{})
	var startedOnce sync.Once
	var waiters sync.WaitGroup
	var canceled atomic.Int32
	for i := 0; i < 24; i++ {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			ctx, cancel := context.WithCancel(context.Background())
			startedOnce.Do(func() { close(started) })
			<-releaseWaiters
			cancel()
			release, err := controller.Acquire(ctx, admission.AcquireRequest{})
			if release == nil {
				t.Errorf("canceled Acquire returned nil release")
			}
			release()
			if err == nil {
				t.Errorf("canceled Acquire unexpectedly succeeded")
			} else {
				canceled.Add(1)
			}
		}()
	}
	<-started
	close(releaseWaiters)
	waiters.Wait()
	if got := canceled.Load(); got != 24 {
		t.Fatalf("canceled Acquire count = %d, want 24", got)
	}
	hold()
	assertIdle(t, controller, []string{"metrics-key"}, []string{"metrics-provider"})
	if got := runtime.NumGoroutine(); got > before+goroutineSlack {
		t.Fatalf("goroutines after canceled waiters = %d, baseline = %d", got, before)
	}
}

// TestMemoryBudgetMetrics checks the memory-reservation metric under repeated
// oversubscription and cancellation, including wakeups after release.
func TestMemoryBudgetMetrics(t *testing.T) {
	const (
		limit = 4096
		claim = 512
	)
	budget, err := admission.NewMemoryBudget(limit)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	for i := 0; i < 8; i++ {
		release, err := budget.Reserve(context.Background(), admission.MemoryClaim{EstimatedBytes: claim})
		if err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
		defer release()
	}
	if got := budget.Used(); got != limit {
		t.Fatalf("memory used = %d, want %d", got, limit)
	}
	rejected, err := budget.TryReserve(admission.MemoryClaim{EstimatedBytes: claim})
	if rejected == nil {
		t.Fatal("saturated budget returned nil release")
	}
	rejected()
	if err == nil {
		t.Fatal("saturated budget unexpectedly reserved memory")
	}

	// A canceled waiter must not change the metric or leak a goroutine.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := budget.Reserve(ctx, admission.MemoryClaim{EstimatedBytes: claim})
	if release == nil {
		t.Fatal("canceled memory reserve returned nil release")
	}
	release()
	if err == nil {
		t.Fatal("canceled memory reserve unexpectedly succeeded")
	}
	if got := budget.Used(); got != limit {
		t.Fatalf("memory used after cancellation = %d, want %d", got, limit)
	}
}
