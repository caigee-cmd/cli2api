package logs

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// TestRequestLedgerMetrics proves that the request ledger never loses Start or
// terminal Finish under queue saturation, that stale-open rows are reconciled
// by the maintenance loop, and that the recorder does not leak goroutines.
func TestRequestLedgerMetrics(t *testing.T) {
	const (
		n              = 700
		goroutineSlack = 32
	)
	store, err := sqlstore.OpenStore(t.TempDir() + "/ledger.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	runtime.GC()
	before := runtime.NumGoroutine()

	recorder := NewRequestRecorder(store)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("ledger_metrics_%04d", i)
			recorder.Start(accounts.RequestLog{ID: id, Status: accounts.RequestStatusStarted})
			recorder.Finish(accounts.RequestLog{ID: id, Status: accounts.RequestStatusOK})
		}(i)
	}
	wg.Wait()
	recorder.Close()

	ctx := context.Background()
	var total int
	if err := store.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM request_logs WHERE id LIKE ?", "ledger_metrics_%").Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != n {
		t.Fatalf("durable request ledger rows = %d, want %d", total, n)
	}
	rows, err := store.DB().QueryContext(ctx, "SELECT id, status FROM request_logs WHERE id LIKE ?", "ledger_metrics_%")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		if status != accounts.RequestStatusOK {
			t.Errorf("request %s ledger status = %q, want terminal OK", id, status)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if got := recorder.DroppedAuxiliaryDetails(); got != 0 {
		t.Fatalf("dropped auxiliary details = %d, want 0", got)
	}
	if got := recorder.DroppedAttempts(); got != 0 {
		t.Fatalf("dropped attempts = %d, want 0", got)
	}
	if got := recorder.FlushTimeouts(); got != 0 {
		t.Fatalf("flush timeouts = %d, want 0", got)
	}
	if got := len(recorder.PersistFailures()); got != 0 {
		t.Fatalf("persist failures = %d, want 0", got)
	}
	if got := len(recorder.SelectingRequests()); got != 0 {
		t.Fatalf("stale open requests = %d, want 0", got)
	}

	// A stale-open row left by a crashed worker must be terminalized by the
	// recurring reconcile path rather than lingering in the ledger.
	staleID := "ledger_stale_open"
	old := time.Now().UTC().Add(-staleRequestThreshold - time.Hour)
	if err := store.StartRequest(ctx, accounts.RequestLog{
		ID:             staleID,
		CreatedAt:      old,
		Status:         accounts.RequestStatusStarted,
		RequestedModel: "metrics-model",
	}); err != nil {
		t.Fatal(err)
	}
	maintenance := NewRequestRecorder(store)
	maintenance.reconcileStaleOnce()
	maintenance.Close()

	lifecycle, err := store.GetRequestLifecycle(ctx, staleID)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.State != sqlstore.RequestLifecycleTerminal || lifecycle.FinishedAt == nil {
		t.Fatalf("stale-open lifecycle = %+v, want terminal with finished_at", lifecycle)
	}
	row, err := store.GetRequestLog(ctx, staleID)
	if err != nil {
		t.Fatal(err)
	}
	if row.ErrorCode != "gateway_stale" {
		t.Fatalf("periodic stale-open error code = %q, want gateway_stale", row.ErrorCode)
	}
	if got := runtime.NumGoroutine(); got > before+goroutineSlack {
		t.Fatalf("goroutines after ledger cycle = %d, baseline = %d", got, before)
	}
}
