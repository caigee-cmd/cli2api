package admission_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func TestConcurrentReleaseIdempotent(t *testing.T) {
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   1,
		APIKeyMaxInFlight:   1,
		ProviderMaxInFlight: 1,
		MemoryBudgetBytes:   64,
	}, nil)
	req := admission.AcquireRequest{
		APIKeyID: "key-a",
		Provider: "provider-a",
		Memory:   admission.MemoryClaim{EstimatedBytes: 32},
	}
	release, err := c.TryAcquire(req)
	if err != nil {
		t.Fatalf("TryAcquire: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 128; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release()
		}()
	}
	wg.Wait()
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})

	// Capacity must be fully restored after concurrent duplicate releases.
	release2, err := c.TryAcquire(req)
	if err != nil {
		t.Fatalf("TryAcquire after concurrent release: %v", err)
	}
	release2()
	release2()
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})
}

func TestConcurrentAdmissionRace(t *testing.T) {
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   8,
		APIKeyMaxInFlight:   4,
		ProviderMaxInFlight: 6,
		MemoryBudgetBytes:   1024,
	}, nil)

	var active int32
	var maxActive int32
	var failures atomic.Int32
	var wg sync.WaitGroup
	for worker := 0; worker < 64; worker++ {
		worker := worker
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				req := admission.AcquireRequest{
					APIKeyID: fmt.Sprintf("key-%d", (worker+i)%5),
					Provider: fmt.Sprintf("provider-%d", (worker+i)%7),
					Memory:   admission.MemoryClaim{EstimatedBytes: 16},
				}
				release, err := c.TryAcquire(req)
				if err != nil {
					var admissionErr *admission.Error
					if release == nil || !errors.As(err, &admissionErr) || admissionErr.HTTPStatus() != 429 {
						failures.Add(1)
					}
					if release != nil {
						release()
					}
					continue
				}
				current := atomic.AddInt32(&active, 1)
				for {
					previous := atomic.LoadInt32(&maxActive)
					if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
						break
					}
				}
				runtime.Gosched()
				// Leave the measured active set before returning the slot; a
				// new admission may legitimately reuse the slot immediately.
				atomic.AddInt32(&active, -1)
				release()
				release()
			}
		}()
	}
	wg.Wait()

	if got := failures.Load(); got != 0 {
		t.Fatalf("saw %d unexpected admission failures", got)
	}
	if got := atomic.LoadInt32(&maxActive); got > 8 {
		t.Fatalf("max concurrent admitted requests = %d, want <= 8", got)
	}
	keys := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		keys = append(keys, fmt.Sprintf("key-%d", i))
	}
	providers := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		providers = append(providers, fmt.Sprintf("provider-%d", i))
	}
	assertIdle(t, c, keys, providers)
}

func TestAcquireWakeupAfterRelease(t *testing.T) {
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight: 1,
		MemoryBudgetBytes: 100,
	}, nil)
	req := admission.AcquireRequest{Memory: admission.MemoryClaim{EstimatedBytes: 50}}

	type acquireResult struct {
		release func()
		err     error
	}
	for i := 0; i < 30; i++ {
		held, err := c.TryAcquire(req)
		if err != nil {
			t.Fatalf("iteration %d hold: %v", i, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		started := make(chan struct{})
		resultCh := make(chan acquireResult, 1)
		go func() {
			close(started)
			release, err := c.Acquire(ctx, req)
			resultCh <- acquireResult{release: release, err: err}
		}()
		<-started
		runtime.Gosched()
		held()
		select {
		case result := <-resultCh:
			cancel()
			if result.err != nil {
				t.Fatalf("iteration %d Acquire error = %v", i, result.err)
			}
			if result.release == nil {
				t.Fatalf("iteration %d Acquire returned nil release", i)
			}
			result.release()
			result.release()
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatalf("iteration %d Acquire did not wake after release", i)
		}
		if got := c.GlobalInFlight(); got != 0 {
			t.Fatalf("iteration %d GlobalInFlight = %d, want 0", i, got)
		}
		if got := c.MemoryUsed(); got != 0 {
			t.Fatalf("iteration %d MemoryUsed = %d, want 0", i, got)
		}
	}
}

func TestWaitingCancellationLeavesNoLeak(t *testing.T) {
	t.Run("global", func(t *testing.T) {
		c := mustNew(t, admission.Config{GlobalMaxInFlight: 1}, nil)
		held, err := c.TryAcquireGlobal()
		if err != nil {
			t.Fatalf("hold global: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			close(started)
			_, err := c.AcquireGlobal(ctx)
			done <- err
		}()
		<-started
		runtime.Gosched()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting AcquireGlobal error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiting AcquireGlobal did not return after cancellation")
		}
		if got := c.GlobalInFlight(); got != 1 {
			t.Fatalf("GlobalInFlight = %d, want 1 while original slot held", got)
		}
		held()
		held()
		if got := c.GlobalInFlight(); got != 0 {
			t.Fatalf("GlobalInFlight after release = %d, want 0", got)
		}
	})

	t.Run("memory", func(t *testing.T) {
		c := mustNew(t, admission.Config{MemoryBudgetBytes: 100}, nil)
		held, err := c.TryReserveMemoryBytes(100)
		if err != nil {
			t.Fatalf("hold memory: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			close(started)
			_, err := c.Acquire(ctx, admission.AcquireRequest{
				Memory: admission.MemoryClaim{EstimatedBytes: 50},
			})
			done <- err
		}()
		<-started
		runtime.Gosched()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting Acquire memory error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiting Acquire memory did not return after cancellation")
		}
		if got := c.GlobalInFlight(); got != 0 {
			t.Fatalf("GlobalInFlight = %d, want 0 after canceled memory wait", got)
		}
		if got := c.MemoryUsed(); got != 100 {
			t.Fatalf("MemoryUsed = %d, want 100 while original claim held", got)
		}
		held()
		held()
		if got := c.MemoryUsed(); got != 0 {
			t.Fatalf("MemoryUsed after release = %d, want 0", got)
		}
	})
}
