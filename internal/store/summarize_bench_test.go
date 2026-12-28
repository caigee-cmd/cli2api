package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// BenchmarkSummarize builds each fixed window once, outside the measured
// queries. A moving clock would lose the oldest rows while seeding 700k.
// Run with -run '^$' -bench '^BenchmarkSummarize$' -benchtime=3x -benchmem.
func BenchmarkSummarize(b *testing.B) {
	if testing.Short() {
		b.Skip("large SQLite fixture")
	}
	for _, n := range []int{50_000, 700_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s, err := OpenStore(filepath.Join(b.TempDir(), "bench.db"))
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			// Fixed 8-account, 32-model workload with disjoint model/credit
			// rankings, explicit zero, unknown usage, and two API keys.
			_, err = s.db.ExecContext(ctx, `
WITH RECURSIVE ids(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM ids WHERE i<7)
INSERT INTO accounts (id, name, provider, provider_region, created_at, updated_at)
SELECT 'a'||i, 'a'||i, 'qoder', CASE i%2 WHEN 0 THEN 'cn' ELSE 'global' END,
       '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM ids`)
			if err != nil {
				b.Fatal(err)
			}
			result, err := s.db.ExecContext(ctx, `
WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i+1 < ?)
INSERT INTO request_logs (id, created_at, status, requested_model, account_id, api_key_id,
                          provider, prompt_tokens, completion_tokens, cache_read_tokens, credits, latency_ms)
SELECT 'r'||i, strftime('%Y-%m-%dT%H:%M:%SZ', '2026-01-01', '+'||(i*86400/?)||' seconds'),
       CASE i%20 WHEN 0 THEN 'error' WHEN 1 THEN 'canceled' WHEN 2 THEN 'incomplete' ELSE 'ok' END,
       'm'||(i%32), 'a'||(i/32%8), 'k'||(i%2), 'qoder', 100+i%500, 50+i%200, 20,
       CASE i%7 WHEN 0 THEN NULL WHEN 1 THEN 0 ELSE (32-i%32)/100.0 END, 200+i%300 FROM seq`, n, n)
			if err != nil {
				b.Fatal(err)
			}
			if inserted, err := result.RowsAffected(); err != nil || inserted != int64(n) {
				b.Fatalf("inserted %d rows, want %d: %v", inserted, n, err)
			}
			from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			to := from.Add(24 * time.Hour)
			b.Run("usage", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					usage, err := s.SummarizeRequestUsage(ctx, from, to, "")
					if err != nil || usage.Totals.Requests != n || len(usage.ByModel) != 20 || len(usage.ByAccount) != 8 || len(usage.ByRealm) != 2 {
						b.Fatalf("incomplete usage window: %+v, %v", usage.Totals, err)
					}
				}
			})
			b.Run("stats", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					stats, err := s.SummarizeRequestLogsWith(ctx, accounts.RequestStatsOptions{From: from, To: to})
					if err != nil || stats.Totals.Requests != n {
						b.Fatalf("incomplete stats window: %+v, %v", stats.Totals, err)
					}
				}
			})
		})
	}
}
