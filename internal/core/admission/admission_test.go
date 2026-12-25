package admission_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func mustNew(t *testing.T, cfg admission.Config, account admission.AccountAdmission) *admission.Controller {
	t.Helper()
	c, err := admission.New(cfg, account)
	if err != nil {
		t.Fatalf("admission.New: %v", err)
	}
	return c
}

func requireAdmissionError(t *testing.T, err error) *admission.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an admission error, got nil")
	}
	var admissionErr *admission.Error
	if !errors.As(err, &admissionErr) {
		t.Fatalf("error %T (%v) is not *admission.Error", err, err)
	}
	return admissionErr
}

func assertIdle(t *testing.T, c *admission.Controller) {
	t.Helper()
	if got := c.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed = %d, want 0", got)
	}
}

func TestDefaultConfigAndZeroSemantics(t *testing.T) {
	cfg := admission.DefaultConfig()
	if cfg.MemoryBudgetBytes != admission.DefaultMemoryBudgetBytes ||
		cfg.RetryAfter != admission.DefaultRetryAfter {
		t.Fatalf("DefaultConfig = %+v", cfg)
	}
	defaulted := admission.NewDefault(nil)
	if got := defaulted.Limits(); got != cfg {
		t.Fatalf("NewDefault limits = %+v, want %+v", got, cfg)
	}
	c := mustNew(t, admission.Config{}, nil)
	if got := c.MemoryAvailable(); got != -1 {
		t.Fatalf("disabled memory budget Available = %d, want -1", got)
	}
	release, err := c.TryReserveMemory(admission.MemoryClaim{EstimatedBytes: 1 << 40})
	if err != nil {
		t.Fatalf("disabled memory budget rejected claim: %v", err)
	}
	if got := c.MemoryUsed(); got != 1<<40 {
		t.Fatalf("MemoryUsed = %d, want %d", got, int64(1<<40))
	}
	release()
	release()
	if got := c.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed after double release = %d, want 0", got)
	}
	if got := c.Limits().RetryAfter; got != admission.DefaultRetryAfter {
		t.Fatalf("zero RetryAfter normalized to %s, want %s", got, admission.DefaultRetryAfter)
	}
	for _, bad := range []admission.Config{
		{MemoryBudgetBytes: -1},
		{RetryAfter: -time.Second},
	} {
		if _, err := admission.New(bad, nil); !errors.Is(err, admission.ErrInvalidConfig) {
			t.Fatalf("New(%+v) error = %v, want ErrInvalidConfig", bad, err)
		}
	}
}

func TestConcurrencyRequestsAreNotRejected(t *testing.T) {
	// The admission controller has no global/API-key/provider concurrency
	// layers. Any number of memory-free requests must be admitted.
	c := mustNew(t, admission.DefaultConfig(), nil)
	releases := make([]func(), 0, 512)
	for i := 0; i < 512; i++ {
		release, err := c.TryAcquire(admission.AcquireRequest{})
		if err != nil {
			t.Fatalf("request %d rejected: %v", i, err)
		}
		releases = append(releases, release)
	}
	for _, release := range releases {
		release()
		release()
	}
	assertIdle(t, c)
}

func TestMemoryBudgetEnforcedAndIdempotentRelease(t *testing.T) {
	c := mustNew(t, admission.Config{MemoryBudgetBytes: 100}, nil)
	first, err := c.TryReserveMemoryBytes(60)
	if err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	second, err := c.TryReserveMemoryBytes(50)
	limitErr := requireAdmissionError(t, err)
	if second == nil {
		t.Fatal("failed reserve must return non-nil release")
	}
	second()
	second()
	if !errors.Is(err, admission.ErrMemoryBudgetExceeded) || limitErr.HTTPStatus() != 503 || limitErr.Code() != admission.CodeMemoryBudgetExceeded {
		t.Fatalf("memory rejection = %+v", limitErr)
	}
	if got := c.MemoryUsed(); got != 60 {
		t.Fatalf("MemoryUsed = %d, want 60", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); first() }()
	}
	wg.Wait()
	assertIdle(t, c)
}

func TestAcquireWaitsForMemoryAndCancellation(t *testing.T) {
	c := mustNew(t, admission.Config{MemoryBudgetBytes: 100}, nil)
	held, err := c.TryReserveMemoryBytes(100)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		release, err := c.Acquire(ctx, admission.AcquireRequest{Memory: admission.MemoryClaim{EstimatedBytes: 50}})
		release()
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Acquire error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire did not return after cancellation")
	}
	held()
	held()
	assertIdle(t, c)
}

func TestNilControllerReturnsUnavailable(t *testing.T) {
	var nilController *admission.Controller
	release, err := nilController.TryReserveMemoryBytes(1)
	if release == nil {
		t.Fatal("nil controller returned nil release")
	}
	release()
	if !errors.Is(err, admission.ErrServiceUnavailable) {
		t.Fatalf("nil controller error = %v, want ErrServiceUnavailable", err)
	}
}

func TestReleaseIsIdempotentUnderConcurrency(t *testing.T) {
	c := mustNew(t, admission.Config{MemoryBudgetBytes: 64}, nil)
	release, err := c.TryAcquire(admission.AcquireRequest{Memory: admission.MemoryClaim{EstimatedBytes: 32}})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 128; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			calls.Add(1)
			release()
		}()
	}
	wg.Wait()
	if calls.Load() != 128 {
		t.Fatalf("release calls = %d", calls.Load())
	}
	assertIdle(t, c)
}
