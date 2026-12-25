package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func (s *Store) InsertRequestLog(ctx context.Context, log accounts.RequestLog) error {
	_, err := s.InsertRequestLogIfAbsent(ctx, log)
	return err
}

// InsertRequestLogIfAbsent writes the row once and treats an existing ID as a
// successful no-op. The recorder uses this for Start so a retry after a partial
// drain cannot manufacture a UNIQUE violation and wedge the pending map.
func (s *Store) InsertRequestLogIfAbsent(ctx context.Context, log accounts.RequestLog) (bool, error) {
	if strings.TrimSpace(log.ID) == "" {
		return false, fmt.Errorf("request log id required")
	}
	if strings.TrimSpace(log.Status) == "" {
		log.Status = accounts.RequestStatusStarted
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now().UTC()
	} else {
		log.CreatedAt = log.CreatedAt.UTC()
	}
	state := requestLifecycleStateForStatus(log.Status)
	created := formatTime(log.CreatedAt)
	lastTransition := created
	terminal := IsTerminalRequestStatus(log.Status)
	if terminal && (log.FinishedAt == nil || log.FinishedAt.IsZero()) {
		now := time.Now().UTC()
		log.FinishedAt = &now
	}
	if terminal && log.FinishedAt != nil {
		lastTransition = formatTime(log.FinishedAt.UTC())
	}
	var finished, attemptingAt, streamingAt any
	if terminal && log.FinishedAt != nil {
		finished = formatTime(*log.FinishedAt)
	}
	if RequestLifecycleRank(state) >= RequestLifecycleRank(RequestLifecycleAttempting) {
		attemptingAt = lastTransition
	}
	if RequestLifecycleRank(state) >= RequestLifecycleRank(RequestLifecycleStreaming) {
		streamingAt = lastTransition
	}
	result, err := s.db.ExecContext(ctx, `
	INSERT OR IGNORE INTO request_logs (
		  id, created_at, finished_at, stream, status, requested_model, mapped_model, requested_reasoning, resolved_reasoning, account_id, api_key_id, provider, routing,
		  prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens, usage_source, credits,
		  latency_ms, ttfb_ms, parse_ms, upstream_start_ms, error_kind, error_code, error_message, attempt_count, message_count, empty_message_indexes, message_roles,
		  lifecycle_state, lifecycle_version, attempting_at, streaming_at, last_transition_at
		) VALUES (`+requestLogUpsertPlaceholders+`)`,
		log.ID, created, finished, boolToInt(log.Stream), log.Status,
		log.RequestedModel, log.MappedModel, strings.TrimSpace(log.RequestedReasoning), strings.TrimSpace(log.ResolvedReasoning), nullIfEmpty(log.AccountID), strings.TrimSpace(log.APIKeyID), strings.TrimSpace(log.Provider), strings.TrimSpace(log.Routing),
		nullableInt(log.PromptTokens), nullableInt(log.CompletionTokens),
		nullableInt(log.CacheReadTokens), nullableInt(log.CacheWriteTokens),
		log.UsageSource, nullableFloat(log.Credits), nullableInt(log.LatencyMs), nullableInt(log.TTFBMs), nullableInt(log.ParseMs), nullableInt(log.UpstreamStartMs),
		log.ErrorKind, log.ErrorCode, log.ErrorMessage, log.AttemptCount, log.MessageCount, encodeIntSlice(log.EmptyMessageIndexes), encodeStringSlice(log.MessageRoles),
		state, int64(1), attemptingAt, streamingAt, lastTransition,
	)
	if err != nil {
		return false, fmt.Errorf("insert request log: %w", err)
	}
	inserted, _ := result.RowsAffected()
	return inserted > 0, nil
}

// UpdateRequestLog is the idempotent UPSERT form: a Finish that wins the race
// with Start creates the terminal row instead of returning not-found, while a
// terminal row is never overwritten by a later non-terminal or terminal write.
func (s *Store) UpdateRequestLog(ctx context.Context, log accounts.RequestLog) error {
	_, err := s.FinishRequestMonotonic(ctx, log)
	return err
}

func (s *Store) InsertRequestAttempt(ctx context.Context, attempt accounts.RequestAttempt) error {
	if strings.TrimSpace(attempt.ID) == "" {
		return fmt.Errorf("request attempt id required")
	}
	if strings.TrimSpace(attempt.RequestID) == "" {
		return fmt.Errorf("request id required")
	}
	if attempt.StartedAt.IsZero() {
		attempt.StartedAt = time.Now().UTC()
	}
	var finished any
	if attempt.FinishedAt != nil {
		finished = formatTime(*attempt.FinishedAt)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin request attempt: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO request_attempts (
  id, request_id, attempt_index, account_id, started_at, finished_at, status, http_status,
  error_kind, error_code, error_message, route_model, latency_ms, prompt_tokens, completion_tokens, usage_source
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		attempt.ID, attempt.RequestID, attempt.AttemptIndex, attempt.AccountID,
		formatTime(attempt.StartedAt), finished, attempt.Status, nullableInt(attempt.HTTPStatus),
		attempt.ErrorKind, attempt.ErrorCode, attempt.ErrorMessage, attempt.RouteModel, nullableInt(attempt.LatencyMs),
		nullableInt(attempt.PromptTokens), nullableInt(attempt.CompletionTokens), attempt.UsageSource,
	); err != nil {
		return fmt.Errorf("insert request attempt: %w", err)
	}
	if attempt.UpstreamStartMs != nil {
		if _, err := tx.ExecContext(ctx, `
UPDATE request_logs SET upstream_start_ms = COALESCE(upstream_start_ms, ?) WHERE id = ?`,
			*attempt.UpstreamStartMs, attempt.RequestID); err != nil {
			return fmt.Errorf("record upstream start: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit request attempt: %w", err)
	}
	return nil
}

func (s *Store) ListRequestLogs(ctx context.Context, filter accounts.RequestLogFilter) (accounts.RequestLogList, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	where, args := buildRequestLogWhere(filter)
	countQuery := "SELECT COUNT(*) FROM request_logs" + where
	var total int
	if err := s.readHandle().QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return accounts.RequestLogList{}, fmt.Errorf("count request logs: %w", err)
	}

	query := `
			SELECT request_logs.id, request_logs.created_at, finished_at, stream, status, requested_model, mapped_model, requested_reasoning, resolved_reasoning, account_id, api_key_id,
			       COALESCE(NULLIF(request_logs.provider, ''), rac.rac_provider, ''), routing,
			       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens, usage_source,
			       COALESCE(request_logs.credits, rud.credit),
			       latency_ms, ttfb_ms, parse_ms, upstream_start_ms, error_kind, error_code, error_message, attempt_count, detail_expired, message_count, empty_message_indexes, message_roles
			FROM request_logs
			LEFT JOIN request_usage_details AS rud ON rud.request_id = request_logs.id` + requestLogsAccountJoin + where + ` ORDER BY request_logs.created_at DESC, request_logs.id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.readHandle().QueryContext(ctx, query, args...)
	if err != nil {
		return accounts.RequestLogList{}, fmt.Errorf("list request logs: %w", err)
	}
	defer rows.Close()

	items := make([]accounts.RequestLog, 0, limit)
	for rows.Next() {
		item, err := scanRequestLog(rows)
		if err != nil {
			return accounts.RequestLogList{}, fmt.Errorf("scan request log: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return accounts.RequestLogList{}, err
	}
	return accounts.RequestLogList{Items: items, Total: total, Limit: limit, Offset: offset}, nil
}

// providerKeyExpr is the effective provider of a request log row: the logged
// provider, else the account's provider, else "(unknown)". Shared by the stats
// grouping and the provider filter so drill-downs match the ranking keys.
// creditExprNullable resolves credits for a row without inventing a zero:
// native request_logs.credits, else request_usage_details.credit, else NULL.
// NULL means "unobserved" and is how SummarizeRequestUsage excludes samples.
// creditExprOrZero adds the trailing 0 used by SummarizeRequestLogs (#361) so
// traffic totals never see NULL. Keep these two as one expression + wrapper 鈥?// do not fork the COALESCE body again.
//
// Callers that use creditExpr* must FROM request_logs with requestLogsCreditJoin
// so rud.credit resolves without a per-row correlated subquery.
const requestLogsCreditJoin = ` LEFT JOIN request_usage_details AS rud ON rud.request_id = request_logs.id`

// requestLogsAccountJoin resolves the account behind a row once per query
// instead of a correlated subquery per row. Columns are renamed so request_logs
// keeps owning `id`, `provider`, and every other shared name.
const requestLogsAccountJoin = ` LEFT JOIN (SELECT id AS rac_id, provider AS rac_provider, provider_region AS rac_region FROM accounts) AS rac ON rac.rac_id = request_logs.account_id`

// sqliteSecondLayout is the timestamp prefix stored for created_at bounds.
const sqliteSecondLayout = "2006-01-02T15:04:05"
const creditExprNullable = `COALESCE(request_logs.credits, rud.credit)`
const creditExprOrZero = `COALESCE(` + creditExprNullable + `, 0)`

// creditExpr is the #361 alias used by SummarizeRequestLogs / namedStats.
const creditExpr = creditExprOrZero

const providerKeyExpr = "COALESCE(NULLIF(request_logs.provider, ''), (SELECT provider FROM accounts WHERE accounts.id = request_logs.account_id), '(unknown)')"

// providerKeyExprJoined is the same value resolved through requestLogsAccountJoin.
// Read paths use it; buildRequestLogWhere keeps the subquery form so DELETE
// statements that reuse the WHERE clause stay single-table.
const providerKeyExprJoined = "COALESCE(NULLIF(request_logs.provider, ''), rac.rac_provider, '(unknown)')"

// SummarizeRequestLogs keeps the original overview contract: all three
// grouped lists, top RequestStatsDefaultLimit rows each.
func (s *Store) SummarizeRequestLogs(ctx context.Context, from, to time.Time) (accounts.RequestStats, error) {
	return s.SummarizeRequestLogsWith(ctx, accounts.RequestStatsOptions{From: from, To: to})
}

// SummarizeRequestLogsWith summarizes a window with per-dimension selection
// and row limits (the usage view asks for one dimension with a large limit).
func (s *Store) SummarizeRequestLogsWith(ctx context.Context, opts accounts.RequestStatsOptions) (accounts.RequestStats, error) {
	return s.summarizeRequestLogsSinglePass(ctx, opts)
}

// requestCreditExpr is the nullable form used by SummarizeRequestUsage so
// CreditSamples / CreditTokens can tell "0 credits observed" from "no reading".
// Alias of creditExprNullable 鈥?see comment above.
const requestCreditExpr = creditExprNullable

// requestRealmExpr resolves the region ("realm") of the account behind a row.
// request_logs has no realm column; each account carries a provider_region
// (global / cn). Unknown or unassigned accounts fall back to '(unknown)'.
const requestRealmExpr = `COALESCE(NULLIF((SELECT provider_region FROM accounts WHERE accounts.id = request_logs.account_id), ''), '(unknown)')`

// requestRealmExprJoined resolves the same realm through requestLogsAccountJoin.
const requestRealmExprJoined = `COALESCE(NULLIF(rac.rac_region, ''), '(unknown)')`

// SummarizeRequestUsage aggregates the token / cache / latency / credit
// breakdown the Overview usage panels need. It reuses the request_logs window
// filter so the numbers line up with the traffic chart. apiKeyID narrows the
// window to one console key ("" = every key).
func (s *Store) SummarizeRequestUsage(ctx context.Context, from, to time.Time, apiKeyID string) (accounts.RequestUsage, error) {
	if from.IsZero() {
		from = time.Now().UTC().Add(-24 * time.Hour)
	}
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from = from.UTC()
	to = to.UTC()
	if !to.After(from) {
		to = from.Add(time.Hour)
	}
	hours := int(to.Sub(from).Round(time.Hour) / time.Hour)
	if hours < 1 {
		hours = 1
	}

	filter := accounts.RequestLogFilter{From: &from, To: &to, APIKeyID: apiKeyID}
	where, args := buildRequestLogWhere(filter)
	usage := accounts.RequestUsage{
		Window:          accounts.RequestStatsWindow{From: from, To: to, Hours: hours},
		ByAccount:       make([]accounts.RequestUsageRow, 0),
		ByModel:         make([]accounts.RequestUsageRow, 0),
		ByRealm:         make([]accounts.RequestUsageRow, 0),
		CreditByAccount: make([]accounts.RequestUsageCreditRow, 0),
		CreditByModel:   make([]accounts.RequestUsageCreditRow, 0),
		Series:          make([]accounts.RequestStatsPoint, 0, hours),
	}

	// Totals: tokens, cache, requests/errors, latency and credit samples.
	totalRow := s.readHandle().QueryRowContext(ctx, `
SELECT
	  COUNT(*),
	  COALESCE(SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0),
	  COALESCE(SUM(COALESCE(prompt_tokens, 0)), 0),
	  COALESCE(SUM(COALESCE(completion_tokens, 0)), 0),
	  COALESCE(SUM(COALESCE(cache_read_tokens, 0)), 0),
	  AVG(CASE WHEN latency_ms IS NOT NULL THEN latency_ms END),
	  COALESCE(SUM(`+requestCreditExpr+`), 0),
	  COALESCE(SUM(CASE WHEN `+requestCreditExpr+` IS NOT NULL THEN 1 ELSE 0 END), 0),
	  COALESCE(SUM(CASE WHEN `+requestCreditExpr+` IS NOT NULL THEN COALESCE(prompt_tokens, 0) + COALESCE(completion_tokens, 0) ELSE 0 END), 0)
FROM request_logs`+requestLogsCreditJoin+where, args...)
	var avgLatency sql.NullFloat64
	if err := totalRow.Scan(
		&usage.Totals.Requests, &usage.Totals.Errors,
		&usage.Totals.PromptTokens, &usage.Totals.CompletionTokens, &usage.Totals.CacheHitTokens,
		&avgLatency,
		&usage.Totals.Credits, &usage.Totals.CreditSamples, &usage.Totals.CreditTokens,
	); err != nil {
		return accounts.RequestUsage{}, fmt.Errorf("summarize request usage: %w", err)
	}
	usage.Totals.TotalTokens = usage.Totals.PromptTokens + usage.Totals.CompletionTokens
	usage.Totals.CacheMissTokens = usage.Totals.PromptTokens - usage.Totals.CacheHitTokens
	if usage.Totals.CacheMissTokens < 0 {
		usage.Totals.CacheMissTokens = 0
	}
	usage.Totals.AvgLatencyMs = roundedNullInt(avgLatency)
	if usage.Totals.Requests > 0 {
		usage.Totals.SuccessRate = float64(usage.Totals.Requests-usage.Totals.Errors) / float64(usage.Totals.Requests)
	}
	if usage.Totals.CreditSamples > 0 && usage.Totals.CreditTokens > 0 {
		value := usage.Totals.Credits / (float64(usage.Totals.CreditTokens) / 1e6)
		usage.Totals.CreditsPer1MTokens = &value
	}

	var err error
	if usage.ByAccount, err = s.summarizeUsageRows(ctx, where, args,
		`COALESCE(NULLIF(account_id, ''), '(unassigned)')`, true); err != nil {
		return accounts.RequestUsage{}, err
	}
	if usage.ByModel, err = s.summarizeUsageRows(ctx, where, args,
		`COALESCE(NULLIF(requested_model, ''), '(unknown)')`, false); err != nil {
		return accounts.RequestUsage{}, err
	}
	if usage.ByRealm, err = s.summarizeUsageRows(ctx, where, args, requestRealmExpr, false); err != nil {
		return accounts.RequestUsage{}, err
	}
	if usage.CreditByAccount, err = s.summarizeCreditRows(ctx, where, args,
		`COALESCE(NULLIF(account_id, ''), '(unassigned)')`, true); err != nil {
		return accounts.RequestUsage{}, err
	}
	if usage.CreditByModel, err = s.summarizeCreditRows(ctx, where, args,
		`COALESCE(NULLIF(requested_model, ''), '(unknown)')`, false); err != nil {
		return accounts.RequestUsage{}, err
	}

	// Series stays empty: Overview traffic chart already loads /api/logs/stats
	// series, and the usage panels never read usage.Series. Skipping the
	// duplicate requestSeries scan keeps the endpoint cheap.
	return usage, nil
}

// summarizeUsageRows groups request_logs by an arbitrary key expression and
// returns token/cache/request/error/latency buckets. When withRealm is set the
// key is an account id and the row carries the account's region.
func (s *Store) summarizeUsageRows(ctx context.Context, where string, args []any, keyExpr string, withRealm bool) ([]accounts.RequestUsageRow, error) {
	realmSel := "''"
	if withRealm {
		realmSel = requestRealmExprJoined
	}
	rows, err := s.readHandle().QueryContext(ctx, `
SELECT `+keyExpr+` AS k,
	  `+realmSel+` AS realm,
	  COUNT(*),
	  COALESCE(SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0),
	  COALESCE(SUM(COALESCE(prompt_tokens, 0)), 0),
	  COALESCE(SUM(COALESCE(completion_tokens, 0)), 0),
	  COALESCE(SUM(COALESCE(cache_read_tokens, 0)), 0),
	  AVG(CASE WHEN latency_ms IS NOT NULL THEN latency_ms END)
FROM request_logs`+requestLogsAccountJoin+where+`
GROUP BY k ORDER BY SUM(COALESCE(prompt_tokens, 0) + COALESCE(completion_tokens, 0)) DESC, k ASC LIMIT 20`, args...)
	if err != nil {
		return nil, fmt.Errorf("summarize request usage rows: %w", err)
	}
	defer rows.Close()
	out := make([]accounts.RequestUsageRow, 0, 20)
	for rows.Next() {
		var (
			row        accounts.RequestUsageRow
			realm      string
			avgLatency sql.NullFloat64
		)
		if err := rows.Scan(&row.Key, &realm, &row.Requests, &row.Errors,
			&row.PromptTokens, &row.CompletionTokens, &row.CacheHitTokens, &avgLatency); err != nil {
			return nil, err
		}
		if withRealm {
			row.Realm = realm
		}
		row.TotalTokens = row.PromptTokens + row.CompletionTokens
		row.CacheMissTokens = row.PromptTokens - row.CacheHitTokens
		if row.CacheMissTokens < 0 {
			row.CacheMissTokens = 0
		}
		row.AvgLatencyMs = roundedNullInt(avgLatency)
		out = append(out, row)
	}
	return out, rows.Err()
}

// summarizeCreditRows groups request_logs by key and returns the credit ledger.
// CreditSamples / CreditTokens only count rows where a credit value was
// observed, so the 鍏戞崲鐜?never divides a credit total by unrelated tokens.
func (s *Store) summarizeCreditRows(ctx context.Context, where string, args []any, keyExpr string, withRealm bool) ([]accounts.RequestUsageCreditRow, error) {
	realmSel := "''"
	if withRealm {
		realmSel = requestRealmExprJoined
	}
	rows, err := s.readHandle().QueryContext(ctx, `
SELECT `+keyExpr+` AS k,
	  `+realmSel+` AS realm,
	  COUNT(*),
	  COALESCE(SUM(CASE WHEN `+requestCreditExpr+` IS NOT NULL THEN 1 ELSE 0 END), 0),
	  COALESCE(SUM(`+requestCreditExpr+`), 0),
	  COALESCE(SUM(CASE WHEN `+requestCreditExpr+` IS NOT NULL THEN COALESCE(prompt_tokens, 0) + COALESCE(completion_tokens, 0) ELSE 0 END), 0),
	  COALESCE(SUM(COALESCE(cache_read_tokens, 0)), 0),
	  COALESCE(SUM(COALESCE(prompt_tokens, 0)), 0)
FROM request_logs`+requestLogsCreditJoin+requestLogsAccountJoin+where+`
GROUP BY k ORDER BY COALESCE(SUM(`+requestCreditExpr+`), 0) DESC, k ASC LIMIT 20`, args...)
	if err != nil {
		return nil, fmt.Errorf("summarize request usage credits: %w", err)
	}
	defer rows.Close()
	out := make([]accounts.RequestUsageCreditRow, 0, 20)
	for rows.Next() {
		var (
			row            accounts.RequestUsageCreditRow
			realm          string
			cacheHitTokens int64
			promptTokens   int64
		)
		if err := rows.Scan(&row.Key, &realm, &row.Requests, &row.CreditSamples,
			&row.Credits, &row.CreditTokens, &cacheHitTokens, &promptTokens); err != nil {
			return nil, err
		}
		if withRealm {
			row.Realm = realm
		}
		row.CacheHitTokens = cacheHitTokens
		row.CacheMissTokens = promptTokens - cacheHitTokens
		if row.CacheMissTokens < 0 {
			row.CacheMissTokens = 0
		}
		if row.CreditSamples > 0 && row.CreditTokens > 0 {
			value := row.Credits / (float64(row.CreditTokens) / 1e6)
			row.CreditsPer1MTokens = &value
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func whereAnd(where, extra string) string {
	if strings.TrimSpace(where) == "" {
		return " WHERE " + extra
	}
	return where + " AND " + extra
}

func roundedNullInt(value sql.NullFloat64) *int {
	if !value.Valid {
		return nil
	}
	rounded := int(value.Float64 + 0.5)
	return &rounded
}

func roundedInt(value int) *int {
	return &value
}

func percentileNearestRank(sorted []int, percentile int) int {
	if len(sorted) == 0 {
		return 0
	}
	if percentile <= 0 {
		return sorted[0]
	}
	if percentile >= 100 {
		return sorted[len(sorted)-1]
	}
	rank := int((float64(percentile) / 100) * float64(len(sorted)))
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}

func (s *Store) GetRequestLog(ctx context.Context, id string) (accounts.RequestLog, error) {
	row := s.readHandle().QueryRowContext(ctx, `
			SELECT request_logs.id, request_logs.created_at, finished_at, stream, status, requested_model, mapped_model, requested_reasoning, resolved_reasoning, account_id, api_key_id,
			       COALESCE(NULLIF(request_logs.provider, ''), rac.rac_provider, ''), routing,
			       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens, usage_source,
			       COALESCE(request_logs.credits, rud.credit),
			       latency_ms, ttfb_ms, parse_ms, upstream_start_ms, error_kind, error_code, error_message, attempt_count, detail_expired, message_count, empty_message_indexes, message_roles
			FROM request_logs`+requestLogsCreditJoin+requestLogsAccountJoin+` WHERE request_logs.id = ?`, strings.TrimSpace(id))
	log, err := scanRequestLog(row)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.RequestLog{}, accounts.ErrRequestLogNotFound
	}
	if err != nil {
		return accounts.RequestLog{}, fmt.Errorf("get request log: %w", err)
	}
	attempts, err := s.listRequestAttempts(ctx, log.ID)
	if err != nil {
		return accounts.RequestLog{}, err
	}
	log.Attempts = attempts
	diagnostic, err := s.getRequestStreamDiagnostic(ctx, log.ID)
	if err != nil {
		return accounts.RequestLog{}, err
	}
	log.StreamDiagnostic = diagnostic
	usageDetail, err := s.getRequestUsageDetail(ctx, log.ID)
	if err != nil {
		return accounts.RequestLog{}, err
	}
	log.UsageDetail = usageDetail
	return log, nil
}

func (s *Store) InsertRequestUsageDetail(ctx context.Context, detail accounts.RequestUsageDetail) error {
	if strings.TrimSpace(detail.RequestID) == "" {
		return fmt.Errorf("request usage detail request id required")
	}
	if detail.CreatedAt.IsZero() {
		detail.CreatedAt = time.Now().UTC()
	}
	detail = accounts.NormalizeUsageDetail(detail)
	// A later unknown/estimated observation must never erase a confirmed
	// upstream value. Only confirmed (non-estimated, sourced) samples can
	// overwrite an existing confirmed row; unknown fills an empty slot only.
	current, err := s.getRequestUsageDetail(ctx, detail.RequestID)
	if err != nil {
		return err
	}
	if current != nil && current.EffectiveValue() != nil && !current.Estimated && strings.TrimSpace(current.Source) != "" {
		currentConfirmed := true
		incomingConfirmed := !detail.Estimated && strings.TrimSpace(detail.Source) != "" && detail.EffectiveValue() != nil
		if !incomingConfirmed && !detail.Reconciled {
			return nil
		}
		if currentConfirmed && !incomingConfirmed {
			// Includes Reconciled=true with EffectiveValue()==nil: an empty
			// reconciliation receipt is not a new usage measurement.
			return nil
		}
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO request_usage_details (request_id, created_at, provider, credit, unit, value, source, estimated, reconciled)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(request_id) DO UPDATE SET
  provider = excluded.provider, credit = excluded.credit, unit = excluded.unit,
  value = excluded.value, source = excluded.source, estimated = excluded.estimated,
  reconciled = excluded.reconciled`,
		detail.RequestID, formatTime(detail.CreatedAt), detail.Provider, nullableFloat(detail.Credit),
		detail.Unit, nullableFloat(detail.Value), detail.Source, boolToInt(detail.Estimated), boolToInt(detail.Reconciled),
	)
	if err != nil {
		return fmt.Errorf("insert request usage detail: %w", err)
	}
	return nil
}

func (s *Store) getRequestUsageDetail(ctx context.Context, requestID string) (*accounts.RequestUsageDetail, error) {
	var detail accounts.RequestUsageDetail
	var created string
	var credit, value sql.NullFloat64
	var estimated, reconciled int
	err := s.readHandle().QueryRowContext(ctx, `
SELECT request_id, created_at, provider, credit, unit, value, source, estimated, reconciled
FROM request_usage_details WHERE request_id = ?`, requestID).Scan(
		&detail.RequestID, &created, &detail.Provider, &credit, &detail.Unit,
		&value, &detail.Source, &estimated, &reconciled,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get request usage detail: %w", err)
	}
	detail.CreatedAt = parseTime(created)
	if credit.Valid {
		v := credit.Float64
		detail.Credit = &v
	}
	if value.Valid {
		v := value.Float64
		detail.Value = &v
	}
	detail.Estimated = estimated != 0
	detail.Reconciled = reconciled != 0
	normalized := accounts.NormalizeUsageDetail(detail)
	return &normalized, nil
}

func (s *Store) InsertRequestStreamDiagnostic(ctx context.Context, diagnostic accounts.RequestStreamDiagnostic) error {
	if strings.TrimSpace(diagnostic.RequestID) == "" {
		return fmt.Errorf("request stream diagnostic request id required")
	}
	if diagnostic.CreatedAt.IsZero() {
		diagnostic.CreatedAt = time.Now().UTC()
	}
	var finished any
	if diagnostic.FinishedAt != nil {
		finished = formatTime(*diagnostic.FinishedAt)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO request_stream_diagnostics (
  request_id, created_at, finished_at, upstream_status, upstream_request_id, context_err,
  cancellation_source, relay_error, sse_event_count, bytes_read, content_length,
  last_event, saw_done
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(request_id) DO UPDATE SET
  finished_at = excluded.finished_at, upstream_status = excluded.upstream_status,
  upstream_request_id = excluded.upstream_request_id, context_err = excluded.context_err,
  cancellation_source = excluded.cancellation_source, relay_error = excluded.relay_error,
  sse_event_count = excluded.sse_event_count, bytes_read = excluded.bytes_read,
  content_length = excluded.content_length, last_event = excluded.last_event,
  saw_done = excluded.saw_done`,
		diagnostic.RequestID, formatTime(diagnostic.CreatedAt), finished, nullableInt(diagnostic.UpstreamStatus),
		diagnostic.UpstreamRequestID, diagnostic.ContextErr, diagnostic.CancellationSource, diagnostic.RelayError,
		diagnostic.SSEEventCount, diagnostic.BytesRead, diagnostic.ContentLength, diagnostic.LastEvent,
		boolToInt(diagnostic.SawDone),
	)
	if err != nil {
		return fmt.Errorf("insert request stream diagnostic: %w", err)
	}
	return nil
}

func (s *Store) getRequestStreamDiagnostic(ctx context.Context, requestID string) (*accounts.RequestStreamDiagnostic, error) {
	var diagnostic accounts.RequestStreamDiagnostic
	var created, finished, upstreamRequestID, contextErr, cancellationSource, relayError string
	var upstreamStatus sql.NullInt64
	var sawDone int
	err := s.readHandle().QueryRowContext(ctx, `
SELECT request_id, created_at, finished_at, upstream_status, upstream_request_id, context_err,
       cancellation_source, relay_error, sse_event_count, bytes_read, content_length,
       last_event, saw_done
FROM request_stream_diagnostics WHERE request_id = ?`, requestID).Scan(
		&diagnostic.RequestID, &created, &finished, &upstreamStatus, &upstreamRequestID, &contextErr,
		&cancellationSource, &relayError, &diagnostic.SSEEventCount, &diagnostic.BytesRead,
		&diagnostic.ContentLength, &diagnostic.LastEvent, &sawDone,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get request stream diagnostic: %w", err)
	}
	diagnostic.CreatedAt = parseTime(created)
	if finished != "" {
		parsed := parseTime(finished)
		diagnostic.FinishedAt = &parsed
	}
	if upstreamStatus.Valid {
		diagnostic.UpstreamStatus = nullIntPtr(upstreamStatus)
	}
	diagnostic.UpstreamRequestID, diagnostic.ContextErr = upstreamRequestID, contextErr
	diagnostic.CancellationSource, diagnostic.RelayError = cancellationSource, relayError
	diagnostic.SawDone = sawDone != 0
	return &diagnostic, nil
}

func (s *Store) listRequestAttempts(ctx context.Context, requestID string) ([]accounts.RequestAttempt, error) {
	rows, err := s.readHandle().QueryContext(ctx, `
SELECT id, request_id, attempt_index, account_id, started_at, finished_at, status, http_status,
       error_kind, error_code, error_message, route_model, latency_ms, prompt_tokens, completion_tokens, usage_source
FROM request_attempts WHERE request_id = ? ORDER BY attempt_index ASC, started_at ASC`, requestID)
	if err != nil {
		return nil, fmt.Errorf("list request attempts: %w", err)
	}
	defer rows.Close()
	items := make([]accounts.RequestAttempt, 0)
	for rows.Next() {
		item, err := scanRequestAttempt(rows)
		if err != nil {
			return nil, fmt.Errorf("scan request attempt: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) ClearRequestLogs(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin clear request logs: %w", err)
	}
	defer tx.Rollback()
	for _, table := range requestLogChildTables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return 0, fmt.Errorf("clear %s: %w", table, err)
		}
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM request_logs`)
	if err != nil {
		return 0, fmt.Errorf("clear request logs: %w", err)
	}
	changed, _ := result.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit clear request logs: %w", err)
	}
	return changed, nil
}

// requestLogChildTables are the tables that hang off request_logs with an
// ON DELETE CASCADE. The cascades are declared in the schema, but relying on
// them alone is fragile: foreign_keys is a per-connection PRAGMA and any
// connection that opens without it leaves orphans behind (see sqliteDSN).
// Purge therefore deletes the children explicitly inside the same transaction
// so retention never depends on connection state.
var requestLogChildTables = []string{
	"request_attempts",
	"request_usage_details",
	"request_stream_diagnostics",
}

// ExpireRequestLogDetail reduces logs older than olderThan to totals: the child
// rows are deleted and the columns that only the log-detail view reads are
// blanked. Everything the usage aggregates touch 鈥?status, stream, model,
// account, key, provider, tokens, cache, credits, latency, ttfb, error_kind 鈥?// is preserved, so the totals for that hour stay exact.
//
// This is the stage that actually bounds the file: on a live deployment the
// child tables were 90% of the bytes, while every text column of request_logs
// together was under 3 MB per 19k rows.
//
// Runs in one transaction so a crash cannot leave a log marked expired with its
// children still present (or vice versa).
func (s *Store) ExpireRequestLogDetail(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		olderThan = 7 * 24 * time.Hour
	}
	cutoff := formatTime(time.Now().UTC().Add(-olderThan))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin request log detail expiry: %w", err)
	}
	defer tx.Rollback()

	expired, err := expireRequestLogDetailWhere(ctx, tx, "created_at < ?", cutoff)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit request log detail expiry: %w", err)
	}
	return expired, nil
}

// expireRequestLogDetailWhere atomically removes the child rows and clears the
// detail-only columns for the selected live-detail logs. Totals stay on the
// request_logs row so usage and cost aggregates remain exact.
func expireRequestLogDetailWhere(ctx context.Context, tx *sql.Tx, where string, args ...any) (int64, error) {
	for _, table := range requestLogChildTables {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE request_id IN (
  SELECT id FROM request_logs WHERE detail_expired = 0 AND `+where+`
)`, args...); err != nil {
			return 0, fmt.Errorf("expire %s detail: %w", table, err)
		}
	}

	// Blank the detail-only columns. Everything the aggregates read stays:
	// created_at, status, stream, requested_model, mapped_model, account_id,
	// api_key_id, provider, prompt_tokens, completion_tokens, cache_read_tokens,
	// cache_write_tokens, credits, latency_ms, ttfb_ms, error_kind, attempt_count.
	// Keep error_kind so the error breakdown still works after expiry; the
	// human-readable error message is what goes. Crucially, never clear
	// finished_at: an expired row must remain visibly terminal. Clearing it used
	// to leave detail_expired=1 with streaming + finished_at=NULL forever, which
	// both the live view and reconcile treated as an abandoned open request.
	// Never expire an open row into an incoherent totals row. Close it as an
	// abandoned request first, then blank the detail in the same transaction.
	now := formatTime(time.Now().UTC())
	terminalArgs := []any{
		accounts.RequestStatusError, now, accounts.KindUnavailable,
		accounts.RequestErrorCodeGatewayRestart, accounts.RequestErrorMessageGatewayRestart, now,
		accounts.RequestStatusStarted, RequestStatusAttempting, accounts.RequestStatusStreaming,
	}
	terminalArgs = append(terminalArgs, args...)
	if _, err := tx.ExecContext(ctx, `
UPDATE request_logs SET
  status = ?,
  finished_at = COALESCE(finished_at, ?),
  error_kind = ?,
  error_code = ?,
  error_message = ?,
  lifecycle_state = 'terminal',
  lifecycle_version = lifecycle_version + 1,
  last_transition_at = ?
WHERE detail_expired = 0
  AND status IN (?, ?, ?)
  AND (
    finished_at IS NULL
    OR lifecycle_state IN ('started', 'attempting', 'streaming')
  )
  AND `+where, terminalArgs...); err != nil {
		return 0, fmt.Errorf("terminalise expiring request logs: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE request_logs SET
  detail_expired = 1,
  error_code = '',
  error_message = '',
  message_roles = '',
  empty_message_indexes = '',
  requested_reasoning = '',
  resolved_reasoning = '',
  routing = ''
WHERE detail_expired = 0 AND `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("blank request log detail: %w", err)
	}
	expired, _ := result.RowsAffected()
	return expired, nil
}

// ReconcileOpenRequestLogs marks request rows left in an in-flight status by a
// previous process as terminal with the gateway_restart reason. It is safe to
// run periodically: only rows whose created_at is older than staleBefore are
// touched, so an active request from a live process is not terminated by the
// maintenance loop. A zero staleBefore reconciles every open row (startup
// semantics). Detail-expired rows are included when they still carry a
// non-terminal status; that state is corrupt and must not be hidden forever.
// The update is idempotent and never clears an existing finished_at.
func (s *Store) ReconcileOpenRequestLogs(ctx context.Context, now time.Time) (int64, error) {
	return s.ReconcileStaleRequestLogsWithReason(ctx, now, 0, accounts.RequestErrorCodeGatewayRestart)
}

// ReconcileStaleRequestLogs is the periodic form with the historical
// gateway_restart reason. Rows created after the cutoff are left alone because
// they may belong to an in-flight request.
func (s *Store) ReconcileStaleRequestLogs(ctx context.Context, now time.Time, staleBefore time.Duration) (int64, error) {
	return s.ReconcileStaleRequestLogsWithReason(ctx, now, staleBefore, accounts.RequestErrorCodeGatewayRestart)
}

// ReconcileStaleRequestLogsWithReason terminalizes abandoned rows with an
// explicit reason code so startup reconciliation (gateway_restart) and runtime
// stale scans (gateway_stale) are distinguishable in the request ledger. The
// WHERE clause is a single terminal guard shared by startup, periodic
// reconcile, and detail expiry: finished_at IS NULL and a non-terminal
// lifecycle_state/status, so terminal wins and finished_at is never cleared.
func (s *Store) ReconcileStaleRequestLogsWithReason(ctx context.Context, now time.Time, staleBefore time.Duration, reasonCode string) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	reasonCode = strings.TrimSpace(reasonCode)
	if reasonCode == "" {
		reasonCode = accounts.RequestErrorCodeGatewayRestart
	}
	reasonMessage := accounts.RequestErrorMessageGatewayRestart
	if reasonCode != accounts.RequestErrorCodeGatewayRestart {
		reasonMessage = "gateway stale scan before request completed"
	}
	nowText := formatTime(now)
	args := []any{
		accounts.RequestStatusError, nowText, accounts.KindUnavailable,
		reasonCode, reasonMessage, nowText,
		accounts.RequestStatusStarted, RequestStatusAttempting, accounts.RequestStatusStreaming,
	}
	query := `
UPDATE request_logs SET
  status = ?,
  finished_at = COALESCE(finished_at, ?),
  error_kind = ?,
  error_code = ?,
  error_message = ?,
  lifecycle_state = 'terminal',
  lifecycle_version = lifecycle_version + 1,
  last_transition_at = ?
WHERE status IN (?, ?, ?)
  AND (
    finished_at IS NULL
    OR lifecycle_state IN ('started', 'attempting', 'streaming')
  )
`
	if staleBefore > 0 {
		query += ` AND created_at < ?`
		args = append(args, formatTime(now.Add(-staleBefore)))
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("reconcile open request logs: %w", err)
	}
	reconciled, _ := result.RowsAffected()
	return reconciled, nil
}

// PurgeRequestLogs deletes rows outside the totals-retention window and reduces
// the oldest excess detail rows to totals. The returned count is the number of
// request rows changed by either operation; age-based deletion still keeps the
// totals table bounded by time, while the row cap only bounds expensive detail.
func (s *Store) PurgeRequestLogs(ctx context.Context, olderThan time.Duration, maxRows int) (int64, error) {
	if olderThan <= 0 {
		olderThan = 7 * 24 * time.Hour
	}
	if maxRows <= 0 {
		maxRows = 20_000
	}
	cutoff := formatTime(time.Now().UTC().Add(-olderThan))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin request log purge: %w", err)
	}
	defer tx.Rollback()

	deleted, err := purgeRequestLogsWhere(ctx, tx, "created_at < ?", cutoff)
	if err != nil {
		return deleted, fmt.Errorf("purge old request logs: %w", err)
	}

	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM request_logs WHERE detail_expired = 0`).Scan(&total); err != nil {
		return deleted, fmt.Errorf("count request logs for cap: %w", err)
	}
	if total > maxRows {
		overflow := total - maxRows
		expired, err := expireRequestLogDetailWhere(ctx, tx, `id IN (
  SELECT id FROM request_logs WHERE detail_expired = 0 ORDER BY created_at ASC, id ASC LIMIT ?
)`, overflow)
		if err != nil {
			return deleted, fmt.Errorf("expire excess request log detail: %w", err)
		}
		deleted += expired
	}
	if err := tx.Commit(); err != nil {
		return deleted, fmt.Errorf("commit request log purge: %w", err)
	}
	return deleted, nil
}

// purgeRequestLogsWhere deletes the matching request_logs rows and every child
// row that points at them. The caller owns the transaction.
func purgeRequestLogsWhere(ctx context.Context, tx *sql.Tx, where string, args ...any) (int64, error) {
	for _, table := range requestLogChildTables {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE request_id IN (SELECT id FROM request_logs WHERE `+where+`)`, args...); err != nil {
			return 0, fmt.Errorf("purge %s: %w", table, err)
		}
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM request_logs WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	deleted, _ := result.RowsAffected()
	return deleted, nil
}

func buildRequestLogWhere(filter accounts.RequestLogFilter) (string, []any) {
	clauses := make([]string, 0, 8)
	args := make([]any, 0, 8)
	if account := strings.TrimSpace(filter.AccountID); account != "" {
		clauses = append(clauses, "account_id = ?")
		args = append(args, account)
	}
	if keyID := strings.TrimSpace(filter.APIKeyID); keyID != "" {
		clauses = append(clauses, "api_key_id = ?")
		args = append(args, keyID)
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}
	if filter.Stream != nil {
		clauses = append(clauses, "stream = ?")
		args = append(args, boolToInt(*filter.Stream))
	}
	if kind := strings.TrimSpace(filter.ErrorKind); kind != "" {
		clauses = append(clauses, "error_kind = ?")
		args = append(args, kind)
	}
	if model := strings.TrimSpace(filter.Model); model != "" {
		clauses = append(clauses, "(requested_model = ? OR mapped_model = ?)")
		args = append(args, model, model)
	}
	if provider := strings.TrimSpace(filter.Provider); provider != "" {
		clauses = append(clauses, providerKeyExpr+" = ?")
		args = append(args, provider)
	}
	if id := strings.TrimSpace(filter.ID); id != "" {
		clauses = append(clauses, "id = ?")
		args = append(args, id)
	}
	if query := strings.TrimSpace(filter.Query); query != "" {
		clauses = append(clauses, "id LIKE ?")
		args = append(args, "%"+query+"%")
	}
	if filter.From != nil && !filter.From.IsZero() {
		// Compare the stored timestamp directly so the (created_at, id) index
		// can range-seek; substr() wrapped the column and forced a full scan.
		// The bound is a 19-char prefix, so equal-second rows still match.
		clauses = append(clauses, "request_logs.created_at >= ?")
		args = append(args, filter.From.UTC().Truncate(time.Second).Format(sqliteSecondLayout))
	}
	if filter.To != nil && !filter.To.IsZero() {
		// Exclusive bound one second past `to` keeps the previous inclusive
		// whole-second semantics without wrapping the column.
		clauses = append(clauses, "request_logs.created_at < ?")
		args = append(args, filter.To.UTC().Truncate(time.Second).Add(time.Second).Format(sqliteSecondLayout))
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func encodeIntSlice(values []int) string {
	if len(values) == 0 {
		return ""
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

func encodeStringSlice(values []string) string {
	if len(values) == 0 {
		return ""
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

func decodeIntSlice(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var values []int
	if json.Unmarshal([]byte(raw), &values) != nil {
		return nil
	}
	return values
}

func decodeStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var values []string
	if json.Unmarshal([]byte(raw), &values) != nil {
		return nil
	}
	return values
}

func scanRequestLog(row rowScanner) (accounts.RequestLog, error) {
	var (
		log                        accounts.RequestLog
		finished, accountID        sql.NullString
		stream                     int
		prompt, completion         sql.NullInt64
		cacheRead, cacheWrite      sql.NullInt64
		credits                    sql.NullFloat64
		latency, ttfb              sql.NullInt64
		parseMs, upstreamStartMs   sql.NullInt64
		emptyIndexes, messageRoles sql.NullString
		created                    string
		detailExpired              int
	)
	err := row.Scan(
		&log.ID, &created, &finished, &stream, &log.Status, &log.RequestedModel, &log.MappedModel, &log.RequestedReasoning, &log.ResolvedReasoning, &accountID, &log.APIKeyID, &log.Provider, &log.Routing,
		&prompt, &completion, &cacheRead, &cacheWrite, &log.UsageSource, &credits,
		&latency, &ttfb, &parseMs, &upstreamStartMs, &log.ErrorKind, &log.ErrorCode, &log.ErrorMessage, &log.AttemptCount, &detailExpired, &log.MessageCount, &emptyIndexes, &messageRoles,
	)
	if err != nil {
		return accounts.RequestLog{}, err
	}
	log.DetailExpired = detailExpired != 0
	log.CreatedAt = parseTime(created)
	log.Stream = stream != 0
	if finished.Valid && finished.String != "" {
		parsed := parseTime(finished.String)
		log.FinishedAt = &parsed
	}
	if accountID.Valid {
		log.AccountID = accountID.String
	}
	log.EmptyMessageIndexes = decodeIntSlice(emptyIndexes.String)
	log.MessageRoles = decodeStringSlice(messageRoles.String)
	log.PromptTokens = nullIntPtr(prompt)
	log.CompletionTokens = nullIntPtr(completion)
	log.CacheReadTokens = nullIntPtr(cacheRead)
	log.CacheWriteTokens = nullIntPtr(cacheWrite)
	log.LatencyMs = nullIntPtr(latency)
	log.TTFBMs = nullIntPtr(ttfb)
	log.ParseMs = nullIntPtr(parseMs)
	log.UpstreamStartMs = nullIntPtr(upstreamStartMs)
	if credits.Valid {
		value := credits.Float64
		log.Credits = &value
	}
	return log, nil
}

func scanRequestAttempt(row rowScanner) (accounts.RequestAttempt, error) {
	var (
		attempt                     accounts.RequestAttempt
		finished                    sql.NullString
		httpStatus                  sql.NullInt64
		latency, prompt, completion sql.NullInt64
		started                     string
	)
	err := row.Scan(
		&attempt.ID, &attempt.RequestID, &attempt.AttemptIndex, &attempt.AccountID, &started, &finished,
		&attempt.Status, &httpStatus, &attempt.ErrorKind, &attempt.ErrorCode, &attempt.ErrorMessage,
		&attempt.RouteModel, &latency, &prompt, &completion, &attempt.UsageSource,
	)
	if err != nil {
		return accounts.RequestAttempt{}, err
	}
	attempt.StartedAt = parseTime(started)
	if finished.Valid && finished.String != "" {
		parsed := parseTime(finished.String)
		attempt.FinishedAt = &parsed
	}
	attempt.HTTPStatus = nullIntPtr(httpStatus)
	attempt.LatencyMs = nullIntPtr(latency)
	attempt.PromptTokens = nullIntPtr(prompt)
	attempt.CompletionTokens = nullIntPtr(completion)
	return attempt, nil
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func nullIfEmpty(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func nullableInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableFloat(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullIntPtr(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	converted := int(value.Int64)
	return &converted
}

// SummarizeModelCosts aggregates token usage and consumed quota per model per
// whole UTC hour. It covers every provider, not only the ones with an official
// list price: subscription accounts still consume quota for unpriced models, and
// the console reports that quota alongside tokens. Rows with a NULL
// prompt_tokens (failed before usage was known) contribute no tokens but still
// count their recorded credits. Credits use the same request_usage_details
// fallback as SummarizeRequestLogs (#361) so Usage page numbers match.
// apiKeyID narrows the aggregate to one console key ("" = every key).
func (s *Store) SummarizeModelCosts(ctx context.Context, from, to time.Time, apiKeyID string) ([]accounts.CostUsageRow, error) {
	if from.IsZero() {
		from = time.Now().UTC().Add(-24 * time.Hour)
	}
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from = from.UTC()
	to = to.UTC()
	if !to.After(from) {
		to = from.Add(time.Hour)
	}

	// Prefer the model actually served over the public requested alias. Older
	// logs without a mapped model fall back to the requested name. Pricing
	// normalizes provider prefixes and regional suffixes after aggregation.
	filter := accounts.RequestLogFilter{From: &from, To: &to, APIKeyID: apiKeyID}
	where, args := buildRequestLogWhere(filter)
	where = whereAnd(where, "COALESCE(NULLIF(TRIM(mapped_model), ''), NULLIF(TRIM(requested_model), ''), '') <> ''")
	rows, err := s.readHandle().QueryContext(ctx, `
SELECT
  COALESCE(NULLIF(TRIM(mapped_model), ''), NULLIF(TRIM(requested_model), ''), '') AS model_id,
  `+providerKeyExprJoined+` AS provider,
  substr(request_logs.created_at, 1, 13) AS hour_key,
  COALESCE(SUM(CASE WHEN prompt_tokens IS NOT NULL OR completion_tokens IS NOT NULL THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(COALESCE(cache_read_tokens, 0)), 0),
  COALESCE(SUM(CASE WHEN prompt_tokens IS NULL THEN 0 ELSE MAX(prompt_tokens - COALESCE(cache_read_tokens, 0), 0) END), 0),
  COALESCE(SUM(COALESCE(completion_tokens, 0)), 0),
  COALESCE(SUM(`+creditExpr+`), 0)
FROM request_logs`+requestLogsCreditJoin+requestLogsAccountJoin+where+`
GROUP BY model_id, `+providerKeyExprJoined+`, hour_key`, args...)
	if err != nil {
		return nil, fmt.Errorf("summarize model costs: %w", err)
	}
	defer rows.Close()

	out := make([]accounts.CostUsageRow, 0, 128)
	for rows.Next() {
		var (
			model    string
			provider string
			hourKey  string
			requests int64
			hit      int64
			miss     int64
			output   int64
			credits  float64
		)
		if err := rows.Scan(&model, &provider, &hourKey, &requests, &hit, &miss, &output, &credits); err != nil {
			return nil, fmt.Errorf("scan model cost row: %w", err)
		}
		hour, err := time.Parse("2006-01-02T15", hourKey)
		if err != nil {
			continue
		}
		out = append(out, accounts.CostUsageRow{
			Model:     model,
			Provider:  provider,
			HourStart: hour.UTC(),
			Requests:  requests,
			Usage:     accounts.TokenUsage{CacheHit: hit, CacheMiss: miss, Output: output},
			Credits:   credits,
		})
	}
	return out, rows.Err()
}
