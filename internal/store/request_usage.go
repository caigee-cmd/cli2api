package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// SummarizeRequestUsage reads one consistent SQLite snapshot. Only the small
// account/model rollup is reused for totals and rankings, never the raw rows.
// Keep the two top-20 lists independent: a high-credit model may have very few
// tokens. Latency and observed credit denominators must survive regrouping.
func (s *Store) SummarizeRequestUsage(ctx context.Context, from, to time.Time, apiKeyID string) (accounts.RequestUsage, error) {
	if from.IsZero() {
		from = time.Now().UTC().Add(-24 * time.Hour)
	}
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from, to = from.UTC(), to.UTC()
	if !to.After(from) {
		to = from.Add(time.Hour)
	}
	hours := max(1, int(to.Sub(from).Round(time.Hour)/time.Hour))
	usage := accounts.RequestUsage{
		Window:          accounts.RequestStatsWindow{From: from, To: to, Hours: hours},
		ByAccount:       []accounts.RequestUsageRow{},
		ByModel:         []accounts.RequestUsageRow{},
		ByRealm:         []accounts.RequestUsageRow{},
		CreditByAccount: []accounts.RequestUsageCreditRow{},
		CreditByModel:   []accounts.RequestUsageCreditRow{},
		Series:          []accounts.RequestStatsPoint{},
	}
	where, args := buildRequestLogWhere(accounts.RequestLogFilter{From: &from, To: &to, APIKeyID: apiKeyID})
	rows, err := s.readHandle().QueryContext(ctx, `
WITH pairs AS MATERIALIZED (
  SELECT COALESCE(NULLIF(account_id, ''), '(unassigned)') AS acct,
         COALESCE(NULLIF(requested_model, ''), '(unknown)') AS model,
         COUNT(*) AS requests, SUM(status='error') AS errors, SUM(status='ok') AS ok,
         SUM(status='incomplete') AS incomplete, SUM(status='canceled') AS canceled,
         SUM(COALESCE(prompt_tokens,0)) AS prompt, SUM(COALESCE(completion_tokens,0)) AS completion,
         SUM(COALESCE(cache_read_tokens,0)) AS hits, SUM(latency_ms) AS latency, COUNT(latency_ms) AS timed,
         TOTAL(`+creditExprNullable+`) AS credits, COUNT(`+creditExprNullable+`) AS samples,
         SUM(CASE WHEN `+creditExprNullable+` IS NOT NULL THEN COALESCE(prompt_tokens,0)+COALESCE(completion_tokens,0) ELSE 0 END) AS observed
  FROM request_logs`+requestLogsCreditJoin+where+`
  GROUP BY acct, model
), grouped AS MATERIALIZED (
  SELECT dim,
         CASE dim WHEN 'account' THEN acct WHEN 'model' THEN model
           WHEN 'realm' THEN COALESCE(NULLIF(a.provider_region,''),'(unknown)') ELSE '' END AS k,
         CASE dim WHEN 'account' THEN COALESCE(NULLIF(a.provider_region,''),'(unknown)') ELSE '' END AS region,
         SUM(requests), SUM(errors), SUM(ok), SUM(incomplete), SUM(canceled),
         SUM(prompt) AS p, SUM(completion) AS c, SUM(hits), SUM(latency)*1.0/SUM(timed),
         TOTAL(credits) AS cost, SUM(samples), SUM(observed)
  FROM pairs LEFT JOIN accounts a ON a.id = acct
  CROSS JOIN (SELECT 'total' AS dim UNION ALL SELECT 'account' UNION ALL SELECT 'model' UNION ALL SELECT 'realm')
  GROUP BY dim, k
), ranked AS (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY dim ORDER BY p+c DESC, k) AS token_rank,
            ROW_NUMBER() OVER (PARTITION BY dim ORDER BY cost DESC, k) AS credit_rank
  FROM grouped
)
SELECT * FROM ranked WHERE token_rank <= 20 OR credit_rank <= 20`, args...)
	if err != nil {
		return accounts.RequestUsage{}, fmt.Errorf("summarize request usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var dim string
		var row accounts.RequestUsageRow
		var credit accounts.RequestUsageCreditRow
		var latency sql.NullFloat64
		var ok, incomplete, canceled, tokenRank, creditRank int
		if err := rows.Scan(&dim, &row.Key, &row.Realm, &row.Requests, &row.Errors, &ok, &incomplete, &canceled,
			&row.PromptTokens, &row.CompletionTokens, &row.CacheHitTokens, &latency,
			&credit.Credits, &credit.CreditSamples, &credit.CreditTokens, &tokenRank, &creditRank); err != nil {
			return accounts.RequestUsage{}, fmt.Errorf("scan request usage: %w", err)
		}
		row.TotalTokens = row.PromptTokens + row.CompletionTokens
		row.CacheMissTokens = max(0, row.PromptTokens-row.CacheHitTokens)
		row.AvgLatencyMs = roundedNullInt(latency)
		credit.Key, credit.Realm, credit.Requests = row.Key, row.Realm, row.Requests
		credit.CacheHitTokens, credit.CacheMissTokens = row.CacheHitTokens, row.CacheMissTokens
		if credit.CreditSamples > 0 && credit.CreditTokens > 0 {
			rate := credit.Credits / (float64(credit.CreditTokens) / 1e6)
			credit.CreditsPer1MTokens = &rate
		}
		switch dim {
		case "total":
			usage.Totals = accounts.RequestUsageTotals{
				Requests: row.Requests, Errors: row.Errors, OK: ok, Incomplete: incomplete, Canceled: canceled,
				TotalTokens: row.TotalTokens, PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
				CacheHitTokens: row.CacheHitTokens, CacheMissTokens: row.CacheMissTokens, AvgLatencyMs: row.AvgLatencyMs,
				Credits: credit.Credits, CreditSamples: credit.CreditSamples, CreditTokens: credit.CreditTokens,
				CreditsPer1MTokens: credit.CreditsPer1MTokens,
				SuccessRate:        float64(row.Requests-row.Errors) / float64(row.Requests),
				CompletionRate:     accounts.RequestCompletionRate(ok, canceled, row.Requests),
			}
		case "account":
			putUsageRank(&usage.ByAccount, tokenRank, row)
			putUsageRank(&usage.CreditByAccount, creditRank, credit)
		case "model":
			putUsageRank(&usage.ByModel, tokenRank, row)
			putUsageRank(&usage.CreditByModel, creditRank, credit)
		case "realm":
			putUsageRank(&usage.ByRealm, tokenRank, row)
		}
	}
	if err := rows.Err(); err != nil {
		return accounts.RequestUsage{}, err
	}
	return usage, nil
}

// The two independent ROW_NUMBER orderings cannot both be the scan order.
func putUsageRank[T any](out *[]T, rank int, value T) {
	if rank > 20 {
		return
	}
	if cap(*out) == 0 {
		*out = make([]T, 0, 20)
	}
	if len(*out) < rank {
		*out = (*out)[:rank]
	}
	(*out)[rank-1] = value
}
