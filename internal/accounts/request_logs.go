package accounts

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	RequestStatusStarted    = "started"
	RequestStatusStreaming  = "streaming"
	RequestStatusOK         = "ok"
	RequestStatusIncomplete = "incomplete"
	RequestStatusError      = "error"
	RequestStatusCanceled   = "canceled"

	AttemptStatusStarted  = "started"
	AttemptStatusOK       = "ok"
	AttemptStatusError    = "error"
	AttemptStatusFailover = "failover"

	// RequestErrorCodeGatewayRestart marks an in-flight request abandoned by a
	// process restart/replacement. Startup reconciliation writes this terminal
	// reason so open rows from the previous process do not linger forever.
	RequestErrorCodeGatewayRestart    = "gateway_restart"
	RequestErrorMessageGatewayRestart = "gateway restarted before request completed"
)

var ErrRequestLogNotFound = errors.New("request log not found")

type RequestLog struct {
	ID                 string     `json:"id"`
	CreatedAt          time.Time  `json:"created_at"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	Stream             bool       `json:"stream"`
	Status             string     `json:"status"`
	RequestedModel     string     `json:"requested_model"`
	MappedModel        string     `json:"mapped_model,omitempty"`
	RequestedReasoning string     `json:"requested_reasoning,omitempty"`
	ResolvedReasoning  string     `json:"resolved_reasoning,omitempty"`
	AccountID          string     `json:"account_id,omitempty"`
	APIKeyID           string     `json:"api_key_id,omitempty"` // console API key id; "" for console-key traffic and legacy rows
	Provider           string     `json:"provider,omitempty"`
	Routing            string     `json:"routing,omitempty"`
	PromptTokens       *int       `json:"prompt_tokens,omitempty"`
	CompletionTokens   *int       `json:"completion_tokens,omitempty"`
	CacheReadTokens    *int       `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   *int       `json:"cache_write_tokens,omitempty"`
	UsageSource        string     `json:"usage_source,omitempty"`
	Credits            *float64   `json:"credits,omitempty"`
	LatencyMs          *int       `json:"latency_ms,omitempty"`
	TTFBMs             *int       `json:"ttfb_ms,omitempty"`
	ParseMs            *int       `json:"parse_ms,omitempty"`
	UpstreamStartMs    *int       `json:"upstream_start_ms,omitempty"`
	ErrorKind          string     `json:"error_kind,omitempty"`
	ErrorCode          string     `json:"error_code,omitempty"`
	ErrorMessage       string     `json:"error_message,omitempty"`
	AttemptCount       int        `json:"attempt_count"`
	// DetailExpired marks a log whose detail rows and detail-only columns were
	// cleared by retention. The aggregate columns (tokens, credits, latency,
	// status, model) are still present, so usage totals stay exact; only the
	// per-request drill-down is gone.
	DetailExpired       bool                     `json:"detail_expired,omitempty"`
	MessageCount        int                      `json:"message_count,omitempty"`
	EmptyMessageIndexes []int                    `json:"empty_message_indexes,omitempty"`
	MessageRoles        []string                 `json:"message_roles,omitempty"`
	Attempts            []RequestAttempt         `json:"attempts,omitempty"`
	StreamDiagnostic    *RequestStreamDiagnostic `json:"stream_diagnostic,omitempty"`
	UsageDetail         *RequestUsageDetail      `json:"usage_detail,omitempty"`
}

// RequestUsageDetail stores one usage/credit observation with its provenance.
// Value is the provider-neutral numeric amount in Unit; Credit is the
// compatibility view of Value in credits. A nil Value/Credit means unknown,
// never a fabricated zero. Source, Estimated and Reconciled describe whether
// the number came from upstream, an estimate, or a later reconciliation.
type RequestUsageDetail struct {
	RequestID  string    `json:"request_id"`
	CreatedAt  time.Time `json:"created_at"`
	Provider   string    `json:"provider,omitempty"`
	Credit     *float64  `json:"credit,omitempty"`
	Value      *float64  `json:"value,omitempty"`
	Unit       string    `json:"unit,omitempty"`
	Source     string    `json:"source,omitempty"`
	Estimated  bool      `json:"estimated,omitempty"`
	Reconciled bool      `json:"reconciled,omitempty"`
}

// EffectiveValue returns the canonical numeric usage value, falling back to
// the legacy Credit field. It keeps nil for unknown observations.
func (d RequestUsageDetail) EffectiveValue() *float64 {
	if d.Value != nil {
		return d.Value
	}
	return d.Credit
}

// NormalizeUsageDetail fills the canonical provenance fields for a detail row
// without inventing a value when the provider supplied none.
func NormalizeUsageDetail(detail RequestUsageDetail) RequestUsageDetail {
	if detail.Value == nil && detail.Credit != nil {
		value := *detail.Credit
		detail.Value = &value
	}
	if detail.Credit == nil && detail.Value != nil {
		credit := *detail.Value
		detail.Credit = &credit
	}
	if strings.TrimSpace(detail.Unit) == "" {
		detail.Unit = "credits"
	}
	detail.Source = strings.TrimSpace(detail.Source)
	if detail.Source == "" && detail.Estimated {
		detail.Source = "estimate"
	}
	return detail
}

type RequestStreamDiagnostic struct {
	RequestID          string     `json:"request_id"`
	CreatedAt          time.Time  `json:"created_at"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	UpstreamStatus     *int       `json:"upstream_status,omitempty"`
	UpstreamRequestID  string     `json:"upstream_request_id,omitempty"`
	ContextErr         string     `json:"context_err,omitempty"`
	CancellationSource string     `json:"cancellation_source,omitempty"`
	RelayError         string     `json:"relay_error,omitempty"`
	SSEEventCount      int        `json:"sse_event_count"`
	BytesRead          int64      `json:"bytes_read"`
	ContentLength      int        `json:"content_length"`
	LastEvent          string     `json:"last_event,omitempty"`
	SawDone            bool       `json:"saw_done"`
	FinishReason       string     `json:"finish_reason,omitempty"`
	// Nil means the adapter did not report limits. Zero means the adapter
	// reported that the corresponding stage had no positive limit.
	RequestedMaxOutputTokens *int `json:"requested_max_output_tokens,omitempty"`
	CatalogMaxOutputTokens   *int `json:"catalog_max_output_tokens,omitempty"`
	SentMaxOutputTokens      *int `json:"sent_max_output_tokens,omitempty"`
}

type RequestAttempt struct {
	ID               string     `json:"id"`
	RequestID        string     `json:"request_id"`
	AttemptIndex     int        `json:"attempt_index"`
	AccountID        string     `json:"account_id,omitempty"`
	StartedAt        time.Time  `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	Status           string     `json:"status"`
	HTTPStatus       *int       `json:"http_status,omitempty"`
	ErrorKind        string     `json:"error_kind,omitempty"`
	ErrorCode        string     `json:"error_code,omitempty"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	RouteModel       string     `json:"route_model,omitempty"`
	LatencyMs        *int       `json:"latency_ms,omitempty"`
	PromptTokens     *int       `json:"prompt_tokens,omitempty"`
	CompletionTokens *int       `json:"completion_tokens,omitempty"`
	UsageSource      string     `json:"usage_source,omitempty"`
	// UpstreamStartMs is transient telemetry inserted by the recorder. It moves
	// the first attempt's receipt-to-upstream duration onto request_logs.
	UpstreamStartMs *int `json:"-"`
}

type RequestLogFilter struct {
	AccountID string
	// APIKeyID narrows the window to requests issued by one console API key.
	APIKeyID  string
	Status    string
	Stream    *bool
	ErrorKind string
	Model     string
	// Provider matches the logged provider, falling back to the account's
	// provider for rows written before provider was recorded.
	Provider string
	ID       string
	Query    string
	From     *time.Time
	To       *time.Time
	Limit    int
	Offset   int
}

type RequestLogList struct {
	Items  []RequestLog `json:"items"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

type RequestStats struct {
	Window    RequestStatsWindow   `json:"window"`
	Totals    RequestStatsTotals   `json:"totals"`
	Latency   RequestStatsLatency  `json:"latency"`
	Gateway   RequestStatsGateway  `json:"gateway"`
	Tokens    RequestStatsTokens   `json:"tokens"`
	Status    []RequestStatsBucket `json:"status"`
	Errors    []RequestStatsBucket `json:"errors"`
	Models    []RequestStatsNamed  `json:"models"`
	Accounts  []RequestStatsNamed  `json:"accounts"`
	Providers []RequestStatsNamed  `json:"providers"`
	// ModelProviders splits each model's traffic by the provider that served
	// it. Credits are provider-scoped: the same model id can be served by
	// several providers whose credit/token rates differ, so a single model
	// credit total is not additive. Present only when the model dimension is
	// computed; keyed by the same model key as Models.
	ModelProviders map[string][]RequestStatsNamed `json:"model_providers,omitempty"`
	Series         []RequestStatsPoint            `json:"series"`
}

type RequestStatsWindow struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Hours int       `json:"hours"`
}

type RequestStatsTotals struct {
	Requests   int `json:"requests"`
	OK         int `json:"ok"`
	Incomplete int `json:"incomplete"`
	Error      int `json:"error"`
	Canceled   int `json:"canceled"`
	Streaming  int `json:"streaming"`
	// SuccessRate keeps its historical meaning: fully completed requests over
	// every request in the window, cancellations included.
	SuccessRate float64 `json:"success_rate"`
	// CompletionRate is the shared cross-endpoint definition; see
	// RequestCompletionRate.
	CompletionRate float64 `json:"completion_rate"`
	Credits        float64 `json:"credits"`
}

// RequestCompletionRate returns the share of requests that produced a complete
// upstream response among the requests the client did not cancel. A cancel is
// client-initiated, so it leaves the denominator; every other status counts
// against the rate. A window without any non-canceled request reports 0.
//
// SuccessRate keeps its historical per-endpoint meaning (RequestStats counts
// only fully completed requests, RequestUsage counts every request that is not
// an error), so the two endpoints disagreed on mixed windows. CompletionRate is
// the single definition both now share.
func RequestCompletionRate(ok, canceled, requests int) float64 {
	denominator := requests - canceled
	if denominator <= 0 || ok <= 0 {
		return 0
	}
	if ok > denominator {
		ok = denominator
	}
	return float64(ok) / float64(denominator)
}

type RequestStatsLatency struct {
	AvgMs     *int `json:"avg_ms,omitempty"`
	P50Ms     *int `json:"p50_ms,omitempty"`
	P95Ms     *int `json:"p95_ms,omitempty"`
	TTFBAvgMs *int `json:"ttfb_avg_ms,omitempty"`
}

// RequestStatsGateway separates client-body parsing from pre-upstream routing
// work. Both durations are measured from request receipt; values stay nil until
// the corresponding milestone was observed.
type RequestStatsGateway struct {
	ParseAvgMs         *int `json:"parse_avg_ms,omitempty"`
	ParseP50Ms         *int `json:"parse_p50_ms,omitempty"`
	ParseP95Ms         *int `json:"parse_p95_ms,omitempty"`
	UpstreamStartAvgMs *int `json:"upstream_start_avg_ms,omitempty"`
	UpstreamStartP50Ms *int `json:"upstream_start_p50_ms,omitempty"`
	UpstreamStartP95Ms *int `json:"upstream_start_p95_ms,omitempty"`
}

type RequestStatsTokens struct {
	Prompt     int64 `json:"prompt"`
	Completion int64 `json:"completion"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Total      int64 `json:"total"`
}

type RequestStatsBucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type RequestStatsNamed struct {
	Key          string `json:"key"`
	Count        int    `json:"count"`
	OK           int    `json:"ok"`
	Error        int    `json:"error"`
	Canceled     int    `json:"canceled"`
	LatencyAvgMs *int   `json:"latency_avg_ms,omitempty"`
	LatencyP95Ms *int   `json:"latency_p95_ms,omitempty"`
	// Usage totals for the group.
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Credits          float64 `json:"credits"`
}

type RequestStatsPoint struct {
	At         time.Time `json:"at"`
	Requests   int       `json:"requests"`
	OK         int       `json:"ok"`
	Error      int       `json:"error"`
	Incomplete int       `json:"incomplete"`
	Canceled   int       `json:"canceled"`
	// Per-bucket usage and latency for the traffic chart's metric switch.
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	LatencyP50Ms     *int  `json:"latency_p50_ms,omitempty"`
	LatencyP95Ms     *int  `json:"latency_p95_ms,omitempty"`
}

// Stats grouping dimensions accepted by RequestStatsOptions.Dims.
const (
	RequestStatsDimModel    = "model"
	RequestStatsDimAccount  = "account"
	RequestStatsDimProvider = "provider"

	// RequestStatsDefaultLimit is the per-dimension row cap when no limit is
	// given (the overview rankings); RequestStatsMaxLimit bounds any request.
	RequestStatsDefaultLimit = 6
	RequestStatsMaxLimit     = 500
)

// RequestStatsOptions selects the window, which grouped lists to compute and
// how many rows each may return. Empty Dims means all three dimensions.
// APIKeyID narrows every aggregate to one console API key, so the usage view
// can report a single key's traffic; empty means all keys.
type RequestStatsOptions struct {
	From     time.Time
	To       time.Time
	Dims     []string
	Limit    int
	APIKeyID string
}

// WantsDim reports whether dim's grouped list should be computed.
func (o RequestStatsOptions) WantsDim(dim string) bool {
	if len(o.Dims) == 0 {
		return true
	}
	for _, d := range o.Dims {
		if d == dim {
			return true
		}
	}
	return false
}

// EffectiveLimit clamps Limit to [1, RequestStatsMaxLimit], defaulting to
// RequestStatsDefaultLimit.
func (o RequestStatsOptions) EffectiveLimit() int {
	if o.Limit <= 0 {
		return RequestStatsDefaultLimit
	}
	if o.Limit > RequestStatsMaxLimit {
		return RequestStatsMaxLimit
	}
	return o.Limit
}

// RequestUsage is the token / credit breakdown behind the Overview usage
// panels. It aggregates request_logs (tokens, prefix-cache hits, latency,
// credits) into per-account / per-model / per-realm rows plus two credit
// ledgers. It is a superset of RequestStats aimed at the "usage detail" and
// "credit deduction history" views rather than the traffic chart.
type RequestUsage struct {
	Window          RequestStatsWindow      `json:"window"`
	Totals          RequestUsageTotals      `json:"totals"`
	ByAccount       []RequestUsageRow       `json:"by_account"`
	ByModel         []RequestUsageRow       `json:"by_model"`
	ByRealm         []RequestUsageRow       `json:"by_realm"`
	CreditByAccount []RequestUsageCreditRow `json:"credit_by_account"`
	CreditByModel   []RequestUsageCreditRow `json:"credit_by_model"`
	// Series is retained for JSON compatibility but left empty; Overview
	// traffic uses /api/logs/stats series instead.
	Series []RequestStatsPoint `json:"series"`
}

type RequestUsageTotals struct {
	TotalTokens        int64    `json:"total_tokens"`
	PromptTokens       int64    `json:"prompt_tokens"`
	CompletionTokens   int64    `json:"completion_tokens"`
	CacheHitTokens     int64    `json:"cache_hit_tokens"`
	CacheMissTokens    int64    `json:"cache_miss_tokens"`
	Requests           int      `json:"requests"`
	Errors             int      `json:"errors"`
	OK                 int      `json:"ok"`
	Incomplete         int      `json:"incomplete"`
	Canceled           int      `json:"canceled"`
	AvgLatencyMs       *int     `json:"avg_latency_ms,omitempty"`
	AvgTokensPerSecond *float64 `json:"avg_tokens_per_second,omitempty"`
	Credits            float64  `json:"credits"`
	CreditTokens       int64    `json:"credit_tokens"`
	CreditSamples      int      `json:"credit_samples"`
	CreditsPer1MTokens *float64 `json:"credits_per_1m_tokens,omitempty"`
	// SuccessRate keeps its historical meaning: every request that is not an
	// error over every request in the window, so incomplete and canceled rows
	// count as successes here. Read CompletionRate for the shared definition.
	SuccessRate float64 `json:"success_rate"`
	// CompletionRate is the shared cross-endpoint definition; see
	// RequestCompletionRate.
	CompletionRate float64 `json:"completion_rate"`
}

type RequestUsageRow struct {
	Key                string   `json:"key"`
	Realm              string   `json:"realm,omitempty"`
	Extra              string   `json:"extra,omitempty"`
	TotalTokens        int64    `json:"total_tokens"`
	PromptTokens       int64    `json:"prompt_tokens"`
	CompletionTokens   int64    `json:"completion_tokens"`
	CacheHitTokens     int64    `json:"cache_hit_tokens"`
	CacheMissTokens    int64    `json:"cache_miss_tokens"`
	Requests           int      `json:"requests"`
	Errors             int      `json:"errors"`
	AvgLatencyMs       *int     `json:"avg_latency_ms,omitempty"`
	AvgTokensPerSecond *float64 `json:"avg_tokens_per_second,omitempty"`
}

type RequestUsageCreditRow struct {
	Key                string   `json:"key"`
	Nickname           string   `json:"nickname,omitempty"`
	Realm              string   `json:"realm,omitempty"`
	Rate               *float64 `json:"rate,omitempty"`
	Requests           int      `json:"requests"`
	CreditSamples      int      `json:"credit_samples"`
	Credits            float64  `json:"credits"`
	CreditTokens       int64    `json:"credit_tokens"`
	CreditsPer1MTokens *float64 `json:"credits_per_1m_tokens,omitempty"`
	CacheHitTokens     int64    `json:"cache_hit_tokens"`
	CacheMissTokens    int64    `json:"cache_miss_tokens"`
}

func NewRequestID() string {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("req_%d", time.Now().UnixNano())
	}
	return "req_" + hex.EncodeToString(raw)
}

func NewAttemptID() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("att_%d", time.Now().UnixNano())
	}
	return "att_" + hex.EncodeToString(raw)
}
