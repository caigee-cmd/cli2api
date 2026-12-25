package executor

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestAcquireAttemptSlotUsesPoolAccountLimitOnly(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "acct-1", Provider: "qoder", MaxInFlight: 1})
	var acquired, released atomic.Int64
	executor := ChatExecutor{
		Pool:              pool,
		OnInFlightAcquire: func(string, string) { acquired.Add(1) },
		OnInFlightRelease: func(string, string) { released.Add(1) },
	}
	release, admitted, err := executor.acquireAttemptSlot(context.Background(), "req-1", "acct-1", "qoder")
	if err != nil || !admitted {
		t.Fatalf("acquireAttemptSlot admitted=%v err=%v", admitted, err)
	}
	if item, _ := pool.ByID("acct-1"); item.InFlight != 1 {
		t.Fatalf("pool InFlight = %d, want 1", item.InFlight)
	}
	if acquired.Load() != 1 {
		t.Fatalf("OnInFlightAcquire calls = %d, want 1", acquired.Load())
	}
	// A second attempt for the same account must lose the pre-dispatch race
	// without consuming the account limit or leaking a slot.
	_, admitted2, err := executor.acquireAttemptSlot(context.Background(), "req-2", "acct-1", "qoder")
	if err != nil || admitted2 {
		t.Fatalf("second acquire admitted=%v err=%v, want admitted=false err=nil", admitted2, err)
	}
	release()
	release()
	if item, _ := pool.ByID("acct-1"); item.InFlight != 0 {
		t.Fatalf("pool InFlight after release = %d, want 0", item.InFlight)
	}
	if released.Load() != 1 {
		t.Fatalf("OnInFlightRelease calls = %d, want 1", released.Load())
	}
}
