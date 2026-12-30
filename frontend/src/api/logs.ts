import { api } from './client'

export type RequestAttempt = {
  id: string
  request_id: string
  attempt_index: number
  account_id?: string
  started_at: string
  finished_at?: string | null
  status: string
  http_status?: number | null
  error_kind?: string
  error_code?: string
  error_message?: string
  route_model?: string
  latency_ms?: number | null
  prompt_tokens?: number | null
  completion_tokens?: number | null
  usage_source?: string
}

export type RequestStreamDiagnostic = {
  request_id: string
  created_at: string
  finished_at?: string | null
  upstream_status?: number | null
  upstream_request_id?: string
  context_err?: string
  cancellation_source?: string
  relay_error?: string
  sse_event_count: number
  bytes_read: number
  content_length: number
  last_event?: string
  saw_done: boolean
  finish_reason?: string
  requested_max_output_tokens?: number
  catalog_max_output_tokens?: number
  sent_max_output_tokens?: number
}

export type RequestUsageDetail = {
  request_id: string
  created_at: string
  provider?: string
  credit?: number | null
  unit?: string
}

export type RequestLog = {
  id: string
  created_at: string
  finished_at?: string | null
  stream: boolean
  status: string
  requested_model: string
  mapped_model?: string
  requested_reasoning?: string
  resolved_reasoning?: string
  account_id?: string
  /** Console API key that issued the request; empty for console-key traffic. */
  api_key_id?: string
  provider?: string
  routing?: string
  prompt_tokens?: number | null
  completion_tokens?: number | null
  cache_read_tokens?: number | null
  cache_write_tokens?: number | null
  usage_source?: string
  credits?: number | null
  latency_ms?: number | null
  ttfb_ms?: number | null
  parse_ms?: number | null
  upstream_start_ms?: number | null
  error_kind?: string
  error_code?: string
  error_message?: string
  attempt_count: number
  message_count?: number
  empty_message_indexes?: number[]
  message_roles?: string[]
  attempts?: RequestAttempt[]
  stream_diagnostic?: RequestStreamDiagnostic
  usage_detail?: RequestUsageDetail
}

export type RequestLogList = {
  items: RequestLog[]
  total: number
  limit: number
  offset: number
}

export type RuntimeLogEntry = {
  id: number
  time: string
  level: string
  account_id?: string
  source?: string
  message: string
}

export type RuntimeLogList = {
  items: RuntimeLogEntry[]
  count: number
  total?: number
  limit?: number
  offset?: number
}

export type RequestStatsWindow = {
  from: string
  to: string
  hours: number
}

export type RequestStatsTotals = {
  requests: number
  ok: number
  incomplete: number
  error: number
  canceled: number
  streaming: number
  success_rate: number
  completion_rate?: number
  credits?: number
}

export type RequestStatsLatency = {
  avg_ms?: number | null
  p50_ms?: number | null
  p95_ms?: number | null
  ttfb_avg_ms?: number | null
}

export type RequestStatsGateway = {
  parse_avg_ms?: number | null
  parse_p50_ms?: number | null
  parse_p95_ms?: number | null
  upstream_start_avg_ms?: number | null
  upstream_start_p50_ms?: number | null
  upstream_start_p95_ms?: number | null
}

export type RequestStatsTokens = {
  prompt: number
  completion: number
  cache_read: number
  cache_write?: number
  total: number
}

export type RequestStatsBucket = {
  key: string
  count: number
}

export type RequestStatsNamed = {
  key: string
  count: number
  ok: number
  error: number
  canceled?: number
  latency_avg_ms?: number | null
  latency_p95_ms?: number | null
  prompt_tokens?: number
  completion_tokens?: number
  cache_read_tokens?: number
  cache_write_tokens?: number
  credits?: number
}

export type RequestStatsPoint = {
  at: string
  requests: number
  ok: number
  error: number
  incomplete?: number
  canceled?: number
  prompt_tokens?: number
  completion_tokens?: number
  cache_read_tokens?: number
  latency_p50_ms?: number | null
  latency_p95_ms?: number | null
}

export type RequestStatsDim = 'model' | 'account' | 'provider'

export type RequestStats = {
  window: RequestStatsWindow
  totals: RequestStatsTotals
  latency: RequestStatsLatency
  gateway: RequestStatsGateway
  tokens: RequestStatsTokens
  status: RequestStatsBucket[]
  errors: RequestStatsBucket[]
  models: RequestStatsNamed[]
  accounts: RequestStatsNamed[]
  providers: RequestStatsNamed[]
  /**
   * Per-model provider split. Credits are scoped to a provider, so a model
   * served by more than one provider must not show an additive credit total.
   * Keyed by the same model key as `models`.
   */
  model_providers?: Record<string, RequestStatsNamed[]>
  series: RequestStatsPoint[]
}

export type RequestLogQuery = {
  account?: string
  api_key?: string
  status?: string
  stream?: boolean
  error_kind?: string
  model?: string
  provider?: string
  id?: string
  q?: string
  from?: string
  to?: string
  limit?: number
  offset?: number
}

/**
 * GET /api/logs/stats. Without dim/limit the response keeps the overview
 * contract (all three grouped lists, top 6 each). dim picks the grouped
 * lists to compute; limit caps their rows (server max 500). api_key narrows
 * every aggregate to one console API key.
 */
export function fetchRequestStats(query: { hours?: number; from?: string; to?: string; dim?: RequestStatsDim[]; limit?: number; api_key?: string } = {}) {
  const params = new URLSearchParams()
  if (query.dim?.length) params.set('dim', query.dim.join(','))
  if (query.limit != null) params.set('limit', String(query.limit))
  if (query.hours != null) params.set('hours', String(query.hours))
  if (query.from) params.set('from', query.from)
  if (query.to) params.set('to', query.to)
  if (query.api_key) params.set('api_key', query.api_key)
  const suffix = params.toString() ? `?${params}` : ''
  return api<RequestStats>(`/api/logs/stats${suffix}`)
}

export function fetchRequestLogs(query: RequestLogQuery = {}) {
  const params = new URLSearchParams()
  if (query.account) params.set('account', query.account)
  if (query.api_key) params.set('api_key', query.api_key)
  if (query.status) params.set('status', query.status)
  if (query.stream != null) params.set('stream', query.stream ? '1' : '0')
  if (query.error_kind) params.set('error_kind', query.error_kind)
  if (query.model) params.set('model', query.model)
  if (query.provider) params.set('provider', query.provider)
  if (query.id) params.set('id', query.id)
  if (query.q) params.set('q', query.q)
  if (query.from) params.set('from', query.from)
  if (query.to) params.set('to', query.to)
  if (query.limit != null) params.set('limit', String(query.limit))
  if (query.offset != null) params.set('offset', String(query.offset))
  const suffix = params.toString() ? `?${params}` : ''
  return api<RequestLogList>(`/api/logs/requests${suffix}`)
}

export function fetchRequestLog(id: string) {
  return api<RequestLog>(`/api/logs/requests/${encodeURIComponent(id)}`)
}

export function clearRequestLogs() {
  return api<{ ok: boolean; deleted: number }>('/api/logs/requests', { method: 'DELETE' })
}

export function fetchRuntimeLogs(query: { after?: number; limit?: number; offset?: number; level?: string; q?: string; account?: string } = {}) {
  const params = new URLSearchParams()
  if (query.after != null) params.set('after', String(query.after))
  if (query.limit != null) params.set('limit', String(query.limit))
  if (query.offset != null) params.set('offset', String(query.offset))
  if (query.level) params.set('level', query.level)
  if (query.q) params.set('q', query.q)
  if (query.account) params.set('account', query.account)
  const suffix = params.toString() ? `?${params}` : ''
  return api<RuntimeLogList>(`/api/logs/runtime${suffix}`)
}
