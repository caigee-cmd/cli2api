package store

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// TestRequestStatusMetricsAgreeAcrossEndpoints pins the two request-metric
// endpoints on the same window. success_rate keeps its historical per-endpoint
// meaning (stats: fully completed; usage: not an error), so a mixed window
// legitimately reports different legacy values. completion_rate is the shared
// definition and must match on both sides.
func TestRequestStatusMetricsAgreeAcrossEndpoints(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	statuses := []string{
		accounts.RequestStatusOK,
		accounts.RequestStatusError,
		accounts.RequestStatusIncomplete,
		accounts.RequestStatusCanceled,
	}
	for i, status := range statuses {
		if err := store.InsertRequestLog(ctx, accounts.RequestLog{
			ID: accounts.NewRequestID(), CreatedAt: base.Add(time.Duration(i) * time.Minute),
			Status: status, RequestedModel: "m", AccountID: "acc", Provider: "workbuddy", AttemptCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	from, to := base.Add(-time.Minute), base.Add(time.Hour)
	usage, err := store.SummarizeRequestUsage(ctx, from, to, "")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.SummarizeRequestLogs(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}

	if usage.Totals.Requests != 4 || usage.Totals.Errors != 1 || usage.Totals.OK != 1 ||
		usage.Totals.Incomplete != 1 || usage.Totals.Canceled != 1 {
		t.Fatalf("usage status counts = %+v", usage.Totals)
	}
	if stats.Totals.Requests != 4 || stats.Totals.OK != 1 || stats.Totals.Error != 1 ||
		stats.Totals.Incomplete != 1 || stats.Totals.Canceled != 1 {
		t.Fatalf("stats status counts = %+v", stats.Totals)
	}

	// Legacy fields keep their documented meaning.
	if math.Abs(usage.Totals.SuccessRate-0.75) > 1e-9 {
		t.Fatalf("usage success_rate = %v, want 0.75 (not-an-error share)", usage.Totals.SuccessRate)
	}
	if math.Abs(stats.Totals.SuccessRate-0.25) > 1e-9 {
		t.Fatalf("stats success_rate = %v, want 0.25 (completed share)", stats.Totals.SuccessRate)
	}

	// 1 completed of the 3 requests the client did not cancel.
	want := 1.0 / 3.0
	if math.Abs(usage.Totals.CompletionRate-want) > 1e-9 {
		t.Fatalf("usage completion_rate = %v, want %v", usage.Totals.CompletionRate, want)
	}
	if math.Abs(stats.Totals.CompletionRate-want) > 1e-9 {
		t.Fatalf("stats completion_rate = %v, want %v", stats.Totals.CompletionRate, want)
	}
	for _, group := range [][]accounts.RequestStatsNamed{stats.Accounts, stats.Models, stats.Providers} {
		if len(group) != 1 || group[0].Count != 4 || group[0].Canceled != 1 {
			t.Fatalf("unexpected grouped cancellation count: %+v", group)
		}
	}
	var ok, incomplete, canceled, failed int
	for _, point := range stats.Series {
		ok += point.OK
		incomplete += point.Incomplete
		canceled += point.Canceled
		failed += point.Error
	}
	if ok != 1 || incomplete != 1 || canceled != 1 || failed != 1 {
		t.Fatalf("unexpected chart counts: ok=%d incomplete=%d canceled=%d error=%d", ok, incomplete, canceled, failed)
	}
}

// TestRequestStatusMetricsHandleCancelOnlyAndEmptyWindows keeps the shared rate
// at zero when there is nothing to divide by, instead of emitting NaN.
func TestRequestStatusMetricsHandleCancelOnlyAndEmptyWindows(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if err := store.InsertRequestLog(ctx, accounts.RequestLog{
			ID: accounts.NewRequestID(), CreatedAt: base.Add(time.Duration(i) * time.Minute),
			Status: accounts.RequestStatusCanceled, RequestedModel: "m", AccountID: "acc", AttemptCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	usage, err := store.SummarizeRequestUsage(ctx, base.Add(-time.Minute), base.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.SummarizeRequestLogs(ctx, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if usage.Totals.Canceled != 2 || stats.Totals.Canceled != 2 {
		t.Fatalf("canceled counts = usage %d stats %d, want 2", usage.Totals.Canceled, stats.Totals.Canceled)
	}
	if usage.Totals.CompletionRate != 0 || stats.Totals.CompletionRate != 0 {
		t.Fatalf("cancel-only completion_rate = usage %v stats %v, want 0",
			usage.Totals.CompletionRate, stats.Totals.CompletionRate)
	}

	emptyFrom, emptyTo := base.Add(24*time.Hour), base.Add(25*time.Hour)
	emptyUsage, err := store.SummarizeRequestUsage(ctx, emptyFrom, emptyTo, "")
	if err != nil {
		t.Fatal(err)
	}
	emptyStats, err := store.SummarizeRequestLogs(ctx, emptyFrom, emptyTo)
	if err != nil {
		t.Fatal(err)
	}
	if emptyUsage.Totals.CompletionRate != 0 || emptyStats.Totals.CompletionRate != 0 {
		t.Fatalf("empty-window completion_rate = usage %v stats %v, want 0",
			emptyUsage.Totals.CompletionRate, emptyStats.Totals.CompletionRate)
	}
}
