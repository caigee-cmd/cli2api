package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type blockingForcedQuotaSnapshotter struct {
	started  chan struct{}
	calls    atomic.Int32
	snapshot *accounts.QuotaSnapshot
}

func (c *blockingForcedQuotaSnapshotter) QuotaSnapshot(context.Context, string, bool) (*accounts.QuotaSnapshot, error) {
	c.calls.Add(1)
	close(c.started)
	return c.snapshot, nil
}

func TestForcedCheckinQuotaWaitsForQuotaGate(t *testing.T) {
	manager, accountID, _ := newFEFORefreshFixture(t)
	holder, ok := manager.acquireQuotaFetch(context.Background(), accountID)
	if !ok {
		t.Fatal("could not acquire quota gate holder")
	}
	client := &blockingForcedQuotaSnapshotter{
		started:  make(chan struct{}),
		snapshot: &accounts.QuotaSnapshot{Remaining: 42, Total: 100, Unit: "credits", FetchedAt: time.Now().UTC().Format(time.RFC3339Nano)},
	}
	done := make(chan struct{})
	go func() {
		manager.refreshForcedQuotaSnapshot(context.Background(), accountID, client)
		close(done)
	}()

	select {
	case <-client.started:
		holder()
		t.Fatal("forced check-in quota bypassed the in-flight account gate")
	case <-time.After(50 * time.Millisecond):
	}
	manager.quotaFetchMu.Lock()
	refs := manager.quotaFetchGates[accountID].refs
	manager.quotaFetchMu.Unlock()
	if refs != 2 {
		holder()
		t.Fatalf("quota gate refs=%d, want holder plus waiter", refs)
	}

	holder()
	select {
	case <-client.started:
	case <-time.After(2 * time.Second):
		t.Fatal("forced check-in quota did not resume after the gate released")
	}
	<-done
	item, _ := manager.Pool().ByID(accountID)
	if item.Quota == nil || item.Quota.Remaining != 42 {
		t.Fatalf("forced quota was not persisted: %+v", item.Quota)
	}
}

func TestForcedCheckinQuotaCancellationDoesNotProbe(t *testing.T) {
	manager, accountID, _ := newFEFORefreshFixture(t)
	holder, ok := manager.acquireQuotaFetch(context.Background(), accountID)
	if !ok {
		t.Fatal("could not acquire quota gate holder")
	}
	client := &blockingForcedQuotaSnapshotter{started: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		manager.refreshForcedQuotaSnapshot(ctx, accountID, client)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	manager.quotaFetchMu.Lock()
	for {
		gate := manager.quotaFetchGates[accountID]
		if gate != nil && gate.refs >= 2 {
			break
		}
		if client.calls.Load() != 0 {
			manager.quotaFetchMu.Unlock()
			holder()
			t.Fatal("forced check-in quota bypassed the quota gate before cancellation")
		}
		if time.Now().After(deadline) {
			manager.quotaFetchMu.Unlock()
			holder()
			t.Fatal("forced check-in quota did not wait on the quota gate")
		}
		manager.quotaFetchMu.Unlock()
		time.Sleep(time.Millisecond)
		manager.quotaFetchMu.Lock()
	}
	manager.quotaFetchMu.Unlock()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled forced quota refresh did not return")
	}
	if calls := client.calls.Load(); calls != 0 {
		t.Fatalf("canceled forced quota issued %d probes", calls)
	}
	holder()
}
