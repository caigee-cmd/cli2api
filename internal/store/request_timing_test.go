package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestRequestLogGatewayTimingRoundTripAndStats(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "gateway-timing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	received := time.Now().UTC().Add(-time.Minute)
	samples := []struct {
		id                  string
		parseMs, upstreamMs int
	}{
		{"req-timing-10", 10, 20},
		{"req-timing-20", 20, 40},
		{"req-timing-30", 30, 60},
	}
	for index, sample := range samples {
		parseMs, upstreamMs := sample.parseMs, sample.upstreamMs
		created := received.Add(time.Duration(index) * time.Millisecond)
		if err := store.InsertRequestLog(ctx, accounts.RequestLog{
			ID: sample.id, CreatedAt: created, Status: accounts.RequestStatusStarted,
			RequestedModel: "timed-model", Stream: true, ParseMs: &parseMs,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertRequestAttempt(ctx, accounts.RequestAttempt{
			ID: "attempt-" + sample.id, RequestID: sample.id, AttemptIndex: 0,
			StartedAt: created.Add(time.Duration(upstreamMs) * time.Millisecond), Status: accounts.AttemptStatusOK,
			UpstreamStartMs: &upstreamMs,
		}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := store.GetRequestLog(ctx, "req-timing-20")
	if err != nil {
		t.Fatal(err)
	}
	if got.ParseMs == nil || *got.ParseMs != 20 {
		t.Fatalf("parse_ms = %v, want 20", got.ParseMs)
	}
	if got.UpstreamStartMs == nil || *got.UpstreamStartMs != 40 {
		t.Fatalf("upstream_start_ms = %v, want 40", got.UpstreamStartMs)
	}

	stats, err := store.SummarizeRequestLogs(ctx, received.Add(-time.Minute), received.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Gateway.ParseAvgMs == nil || *stats.Gateway.ParseAvgMs != 20 {
		t.Fatalf("parse average = %v, want 20", stats.Gateway.ParseAvgMs)
	}
	if stats.Gateway.ParseP50Ms == nil || *stats.Gateway.ParseP50Ms != 20 {
		t.Fatalf("parse p50 = %v, want 20", stats.Gateway.ParseP50Ms)
	}
	if stats.Gateway.ParseP95Ms == nil || *stats.Gateway.ParseP95Ms != 30 {
		t.Fatalf("parse p95 = %v, want 30", stats.Gateway.ParseP95Ms)
	}
	if stats.Gateway.UpstreamStartAvgMs == nil || *stats.Gateway.UpstreamStartAvgMs != 40 {
		t.Fatalf("upstream average = %v, want 40", stats.Gateway.UpstreamStartAvgMs)
	}
	if stats.Gateway.UpstreamStartP50Ms == nil || *stats.Gateway.UpstreamStartP50Ms != 40 {
		t.Fatalf("upstream p50 = %v, want 40", stats.Gateway.UpstreamStartP50Ms)
	}
	if stats.Gateway.UpstreamStartP95Ms == nil || *stats.Gateway.UpstreamStartP95Ms != 60 {
		t.Fatalf("upstream p95 = %v, want 60", stats.Gateway.UpstreamStartP95Ms)
	}
}
