package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestStoreSeparatesWriterAndQueryOnlyReaders(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "read-pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if store.readDB == nil || store.readDB == store.db {
		t.Fatal("read pool must be a separate database handle")
	}
	if got := store.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writer MaxOpenConnections = %d, want 1", got)
	}
	if got := store.readDB.Stats().MaxOpenConnections; got != sqliteReadConns {
		t.Fatalf("reader MaxOpenConnections = %d, want %d", got, sqliteReadConns)
	}
	var queryOnly int
	if err := store.readDB.QueryRow("PRAGMA query_only").Scan(&queryOnly); err != nil {
		t.Fatal(err)
	}
	if queryOnly != 1 {
		t.Fatalf("reader query_only = %d, want 1", queryOnly)
	}
	if _, err := store.readDB.Exec("CREATE TABLE reader_must_not_write (id INTEGER)"); err == nil {
		t.Fatal("query-only reader accepted a schema write")
	}
}

func TestReadPoolServesRequestLogViewsDuringWriterTransaction(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "read-during-write.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	created := time.Now().UTC()
	if err := store.InsertRequestLog(ctx, accounts.RequestLog{
		ID:             accounts.NewRequestID(),
		CreatedAt:      created,
		Status:         accounts.RequestStatusOK,
		RequestedModel: "read-pool-test",
		AccountID:      "acc_read_pool",
		Provider:       "qoder",
	}); err != nil {
		t.Fatal(err)
	}

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE request_logs SET requested_model = requested_model`); err != nil {
		t.Fatal(err)
	}

	type readResult struct {
		list  accounts.RequestLogList
		stats accounts.RequestStats
		costs []accounts.CostUsageRow
		err   error
	}
	done := make(chan readResult, 1)
	go func() {
		var result readResult
		result.list, result.err = store.ListRequestLogs(ctx, accounts.RequestLogFilter{Limit: 10})
		if result.err != nil {
			done <- result
			return
		}
		result.stats, result.err = store.SummarizeRequestLogs(ctx, created.Add(-time.Hour), created.Add(time.Hour))
		if result.err != nil {
			done <- result
			return
		}
		result.costs, result.err = store.SummarizeModelCosts(ctx, created.Add(-time.Hour), created.Add(time.Hour), "")
		done <- result
	}()

	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.list.Total != 1 || len(result.list.Items) != 1 {
			t.Fatalf("list result = %+v", result.list)
		}
		if result.stats.Totals.Requests != 1 {
			t.Fatalf("stats result = %+v", result.stats)
		}
		if len(result.costs) != 1 || result.costs[0].Model != "read-pool-test" {
			t.Fatalf("cost result = %+v", result.costs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read pool was blocked by the open writer transaction")
	}
}
