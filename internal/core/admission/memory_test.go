package admission_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func TestMemoryClaimAndBudget(t *testing.T) {
	if got := (admission.MemoryClaim{DeclaredBytes: 100, EstimatedBytes: 80}).Bytes(); got != 100 {
		t.Fatalf("claim bytes with larger declared = %d, want 100", got)
	}
	if got := (admission.MemoryClaim{DeclaredBytes: 20, EstimatedBytes: 80}).Bytes(); got != 80 {
		t.Fatalf("claim bytes with larger estimate = %d, want 80", got)
	}
	if got := (admission.MemoryClaim{}).Bytes(); got != 0 {
		t.Fatalf("zero claim bytes = %d, want 0", got)
	}
	if err := (admission.MemoryClaim{DeclaredBytes: -1}).Validate(); !errors.Is(err, admission.ErrInvalidClaim) {
		t.Fatalf("negative declared claim validation = %v, want ErrInvalidClaim", err)
	}
	if err := (admission.MemoryClaim{EstimatedBytes: -1}).Validate(); !errors.Is(err, admission.ErrInvalidClaim) {
		t.Fatalf("negative estimated claim validation = %v, want ErrInvalidClaim", err)
	}

	budget, err := admission.NewMemoryBudget(100)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	claim := admission.MemoryClaim{DeclaredBytes: 60, EstimatedBytes: 50}
	hold, err := budget.TryReserve(claim)
	if err != nil {
		t.Fatalf("reserve 60: %v", err)
	}
	if got := budget.Used(); got != 60 {
		t.Fatalf("Used = %d, want 60", got)
	}
	if got := budget.Available(); got != 40 {
		t.Fatalf("Available = %d, want 40", got)
	}
	if got := budget.Limit(); got != 100 {
		t.Fatalf("Limit = %d, want 100", got)
	}
	if got := budget.Snapshot(); got != (admission.MemorySnapshot{Limit: 100, Used: 60, Available: 40}) {
		t.Fatalf("Snapshot = %+v", got)
	}

	rejected, err := budget.TryReserveBytes(50)
	if rejected == nil {
		t.Fatal("rejected reserve must return a non-nil release")
	}
	rejected()
	rejected()
	limitErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrMemoryBudgetExceeded) {
		t.Fatalf("errors.Is(ErrMemoryBudgetExceeded) = false for %v", err)
	}
	if limitErr.Layer != admission.LayerMemory || limitErr.HTTPStatus() != 503 || limitErr.Code() != admission.CodeMemoryBudgetExceeded {
		t.Fatalf("memory rejection = %+v status=%d code=%q", limitErr, limitErr.HTTPStatus(), limitErr.Code())
	}
	if limitErr.Limit != 100 || limitErr.InUse != 60 || limitErr.Requested != 50 {
		t.Fatalf("memory rejection accounting = %+v", limitErr)
	}
	if limitErr.IsPermanent() {
		t.Fatal("transient memory rejection marked permanent")
	}
	if got := limitErr.RetryAfterHeader(); got != "1" {
		t.Fatalf("memory Retry-After = %q, want 1", got)
	}

	hold2, err := budget.TryReserve(admission.MemoryClaim{EstimatedBytes: 40})
	if err != nil {
		t.Fatalf("reserve remaining 40: %v", err)
	}
	if got := budget.Used(); got != 100 {
		t.Fatalf("Used after second reserve = %d, want 100", got)
	}
	if got := budget.Available(); got != 0 {
		t.Fatalf("Available after second reserve = %d, want 0", got)
	}

	// Concurrent duplicate releases must subtract exactly one reservation.
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hold()
		}()
	}
	wg.Wait()
	if got := budget.Used(); got != 40 {
		t.Fatalf("Used after concurrent duplicate release = %d, want 40", got)
	}
	hold2()
	hold2()
	if got := budget.Used(); got != 0 {
		t.Fatalf("Used after all releases = %d, want 0", got)
	}

	zero, err := budget.TryReserveBytes(0)
	if err != nil {
		t.Fatalf("zero-byte reserve: %v", err)
	}
	zero()
	zero()
	if got := budget.Used(); got != 0 {
		t.Fatalf("Used after zero-byte reserve = %d, want 0", got)
	}

	oversized, err := budget.TryReserveBytes(101)
	if oversized == nil {
		t.Fatal("oversized reserve must return a non-nil release")
	}
	oversized()
	oversized()
	oversizedErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrMemoryBudgetExceeded) || !oversizedErr.IsPermanent() || oversizedErr.HTTPStatus() != 503 {
		t.Fatalf("oversized reserve = %+v permanent=%v", oversizedErr, oversizedErr.IsPermanent())
	}
	if got := budget.Used(); got != 0 {
		t.Fatalf("Used after oversized reserve = %d, want 0", got)
	}

	unlimited, err := admission.NewMemoryBudget(0)
	if err != nil {
		t.Fatalf("unlimited NewMemoryBudget: %v", err)
	}
	unlimitedRelease, err := unlimited.TryReserveBytes(1 << 40)
	if err != nil {
		t.Fatalf("unlimited reserve: %v", err)
	}
	if got := unlimited.Used(); got != 1<<40 {
		t.Fatalf("unlimited Used = %d, want %d", got, int64(1<<40))
	}
	if got := unlimited.Available(); got != -1 {
		t.Fatalf("unlimited Available = %d, want -1", got)
	}
	if got := unlimited.Snapshot(); got != (admission.MemorySnapshot{Limit: 0, Used: 1 << 40, Available: -1}) {
		t.Fatalf("unlimited Snapshot = %+v", got)
	}
	unlimitedRelease()
	unlimitedRelease()
	if got := unlimited.Used(); got != 0 {
		t.Fatalf("unlimited Used after release = %d, want 0", got)
	}

	// The zero value is a usable unlimited budget as well.
	var zeroBudget admission.MemoryBudget
	zeroRelease, err := zeroBudget.TryReserveBytes(10)
	if err != nil {
		t.Fatalf("zero-value budget reserve: %v", err)
	}
	if got := zeroBudget.Used(); got != 10 {
		t.Fatalf("zero-value budget Used = %d, want 10", got)
	}
	zeroRelease()
	zeroRelease()
	if got := zeroBudget.Used(); got != 0 {
		t.Fatalf("zero-value budget Used after release = %d, want 0", got)
	}
}

func TestMemoryReserveCancellationAndWakeup(t *testing.T) {
	budget, err := admission.NewMemoryBudget(100)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	hold, err := budget.TryReserveBytes(100)
	if err != nil {
		t.Fatalf("hold budget: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := budget.Reserve(ctx, admission.MemoryClaim{EstimatedBytes: 10})
	if release == nil {
		t.Fatal("canceled Reserve returned nil release")
	}
	release()
	release()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Reserve error = %v, want context.Canceled", err)
	}
	if got := budget.Used(); got != 100 {
		t.Fatalf("Used after canceled Reserve = %d, want 100", got)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := budget.Reserve(ctx2, admission.MemoryClaim{EstimatedBytes: 10})
		done <- err
	}()
	<-started
	cancel2()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting Reserve error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting Reserve did not return after cancellation")
	}
	if got := budget.Used(); got != 100 {
		t.Fatalf("Used after waiting cancellation = %d, want 100", got)
	}

	hold()
	hold()
	if got := budget.Used(); got != 0 {
		t.Fatalf("Used after releasing hold = %d, want 0", got)
	}

	// A reservation larger than the entire budget must fail immediately, even
	// with a background context that would otherwise wait forever.
	oversized, err := budget.Reserve(context.Background(), admission.MemoryClaim{EstimatedBytes: 101})
	if oversized == nil {
		t.Fatal("oversized Reserve returned nil release")
	}
	oversized()
	oversizedErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrMemoryBudgetExceeded) || !oversizedErr.IsPermanent() {
		t.Fatalf("oversized Reserve = %+v permanent=%v", oversizedErr, oversizedErr.IsPermanent())
	}

	// Exercise the lost-wakeup boundary repeatedly: release can happen either
	// just before or just after the waiter observes the full budget.
	type reserveResult struct {
		release func()
		err     error
	}
	for i := 0; i < 50; i++ {
		held, err := budget.TryReserveBytes(100)
		if err != nil {
			t.Fatalf("iteration %d hold: %v", i, err)
		}
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 2*time.Second)
		waitStarted := make(chan struct{})
		resultCh := make(chan reserveResult, 1)
		go func() {
			close(waitStarted)
			release, err := budget.Reserve(waitCtx, admission.MemoryClaim{EstimatedBytes: 50})
			resultCh <- reserveResult{release: release, err: err}
		}()
		<-waitStarted
		runtime.Gosched()
		held()
		select {
		case result := <-resultCh:
			waitCancel()
			if result.err != nil {
				t.Fatalf("iteration %d Reserve error = %v", i, result.err)
			}
			if result.release == nil {
				t.Fatalf("iteration %d Reserve returned nil release", i)
			}
			result.release()
			result.release()
		case <-time.After(2 * time.Second):
			waitCancel()
			t.Fatalf("iteration %d Reserve did not wake after release", i)
		}
		if got := budget.Used(); got != 0 {
			t.Fatalf("iteration %d Used = %d, want 0", i, got)
		}
	}

	// Nil budgets fail closed with 503 service unavailable.
	var nilBudget *admission.MemoryBudget
	nilRelease, err := nilBudget.Reserve(context.Background(), admission.MemoryClaim{EstimatedBytes: 1})
	if nilRelease == nil {
		t.Fatal("nil budget Reserve returned nil release")
	}
	nilRelease()
	nilErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrServiceUnavailable) || nilErr.HTTPStatus() != 503 {
		t.Fatalf("nil budget Reserve error = %v, want 503 service unavailable", err)
	}

	if _, err := budget.ReserveBytes(context.Background(), -1); !errors.Is(err, admission.ErrInvalidClaim) {
		t.Fatalf("negative ReserveBytes error = %v, want ErrInvalidClaim", err)
	}
}
