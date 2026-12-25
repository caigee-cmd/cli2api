package admission_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func TestConcurrentMemoryAdmissionRace(t *testing.T) {
	c := mustNew(t, admission.Config{MemoryBudgetBytes: 1024}, nil)
	var failures atomic.Int32
	var wg sync.WaitGroup
	for worker := 0; worker < 64; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				release, err := c.TryAcquire(admission.AcquireRequest{
					Memory: admission.MemoryClaim{EstimatedBytes: 16},
				})
				if err != nil {
					var admissionErr *admission.Error
					if release == nil || !errors.As(err, &admissionErr) || admissionErr.HTTPStatus() != 503 {
						failures.Add(1)
					}
				}
				runtime.Gosched()
				release()
				release()
			}
		}()
	}
	wg.Wait()
	if got := failures.Load(); got != 0 {
		t.Fatalf("saw %d unexpected admission failures", got)
	}
	assertIdle(t, c)
}

func TestAcquireWakeupAfterMemoryRelease(t *testing.T) {
	c := mustNew(t, admission.Config{MemoryBudgetBytes: 100}, nil)
	req := admission.AcquireRequest{Memory: admission.MemoryClaim{EstimatedBytes: 50}}
	for i := 0; i < 30; i++ {
		held, err := c.TryAcquire(req)
		if err != nil {
			t.Fatalf("iteration %d hold: %v", i, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		resultCh := make(chan error, 1)
		go func() {
			release, err := c.Acquire(ctx, req)
			if release != nil {
				release()
			}
			resultCh <- err
		}()
		runtime.Gosched()
		held()
		select {
		case err := <-resultCh:
			cancel()
			if err != nil {
				t.Fatalf("iteration %d Acquire error = %v", i, err)
			}
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatalf("iteration %d Acquire did not wake after release", i)
		}
		assertIdle(t, c)
	}
}
