package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestSummarizeQualitySignals(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	base := time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC)
	mk := func(i int, status string, ttfb, latency, completion int, up, down, flush string) accounts.RequestLog {
		log := accounts.RequestLog{
			ID: accounts.NewRequestID(), CreatedAt: base.Add(time.Duration(i) * time.Minute),
			Status: status, RequestedModel: "m", AccountID: "acc", Provider: "p",
			UpstreamTerminal: up, DownstreamTerminal: down, FlushState: flush,
		}
		if ttfb > 0 {
			log.TTFBMs = &ttfb
		}
		if latency > 0 {
			log.LatencyMs = &latency
		}
		if completion > 0 {
			log.CompletionTokens = &completion
		}
		return log
	}

	rows := []accounts.RequestLog{
		mk(0, accounts.RequestStatusOK, 100, 200, 40, "done", "done", "ok"),
		mk(1, accounts.RequestStatusOK, 300, 400, 80, "done", "done", "ok"),
		mk(2, accounts.RequestStatusIncomplete, 0, 0, 0, "eof", "none", "ok"),
		mk(3, accounts.RequestStatusError, 0, 0, 0, "none", "error", "error"),
	}
	for _, row := range rows {
		if err := store.InsertRequestLog(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := store.SummarizeRequestLogs(ctx, base.Add(-time.Minute), base.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	if stats.Quality.Requests != 4 || stats.Quality.OK != 2 || stats.Quality.Errored != 1 {
		t.Fatalf("quality counts = %+v", stats.Quality)
	}
	if stats.Quality.Lost != 2 {
		t.Fatalf("lost = %d, want 2", stats.Quality.Lost)
	}
	if stats.Quality.LossRate != 0.5 {
		t.Fatalf("loss rate = %v, want 0.5", stats.Quality.LossRate)
	}
	if stats.Quality.ErrorRate != 0.25 {
		t.Fatalf("error rate = %v, want 0.25", stats.Quality.ErrorRate)
	}
	if stats.Quality.AvgOutputTPS <= 0 {
		t.Fatalf("avg output tps = %v, want positive", stats.Quality.AvgOutputTPS)
	}
	if stats.Latency.TTFTP50Ms == nil || stats.Latency.TTFTP95Ms == nil {
		t.Fatalf("ttft percentiles = %+v", stats.Latency)
	}
}
