package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func TestAcquireAttemptSlotUsesSingleAdmissionLease(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "acct-1", Provider: "qoder", MaxInFlight: 1})
	var acquired, released atomic.Int64
	account := admission.NewAccountCallbacks(
		func(string) bool { acquired.Add(1); return true },
		func(string) { released.Add(1) },
	)
	controller, err := admission.New(admission.Config{
		GlobalMaxInFlight: 4, ProviderMaxInFlight: 1, MemoryBudgetBytes: 1 << 20,
		RetryAfter: time.Millisecond,
	}, account)
	if err != nil {
		t.Fatal(err)
	}
	executor := ChatExecutor{Pool: pool, Admission: controller}
	release, admitted, err := executor.acquireAttemptSlot(context.Background(), "req-1", "acct-1", "qoder")
	if err != nil || !admitted {
		t.Fatalf("acquireAttemptSlot admitted=%v err=%v", admitted, err)
	}
	if acquired.Load() != 1 || controller.ProviderInFlight("qoder") != 1 {
		t.Fatalf("acquired=%d provider=%d, want 1/1", acquired.Load(), controller.ProviderInFlight("qoder"))
	}
	if item, _ := pool.ByID("acct-1"); item.InFlight != 0 {
		t.Fatalf("pool slot acquired a second time: %d", item.InFlight)
	}
	release()
	release()
	if released.Load() != 1 || controller.ProviderInFlight("qoder") != 0 {
		t.Fatalf("released=%d provider=%d, want 1/0", released.Load(), controller.ProviderInFlight("qoder"))
	}
}

func TestAcquireAttemptSlotReleasesProviderWhenAccountRejected(t *testing.T) {
	var called atomic.Bool
	account := admission.NewAccountCallbacks(
		func(string) bool { called.Store(true); return false },
		func(string) {},
	)
	controller, err := admission.New(admission.Config{ProviderMaxInFlight: 1}, account)
	if err != nil {
		t.Fatal(err)
	}
	executor := ChatExecutor{Admission: controller}
	_, admitted, err := executor.acquireAttemptSlot(context.Background(), "req-1", "acct-1", "qoder")
	if err == nil || admitted || !called.Load() {
		t.Fatalf("admitted=%v err=%v called=%v", admitted, err, called.Load())
	}
	if got := controller.ProviderInFlight("qoder"); got != 0 {
		t.Fatalf("provider slot leaked after account rejection: %d", got)
	}
}
