/**
 * Pure URL-serialization and display helpers for LogsPage.
 *
 * Lives here so they can be unit-tested in Node without a DOM. The timeRange
 * import uses a relative path so Node resolves it without the Vite @/ alias.
 */
import type { RuntimeLogEntry } from '../api/logs.ts'
import { dateValueToISO, isoToDateValue, type DateRangeValue } from '../components/ui/timeRange.ts'

export type PageTab = 'requests' | 'runtime'
export type RequestFilter = 'all' | 'ok' | 'incomplete' | 'error' | 'canceled'
export type RuntimeFilter = 'all' | 'info' | 'warn' | 'error'
export type StreamFilter = 'all' | 'stream' | 'sync'
export type TimeRange = 'all' | '1h' | '24h' | '7d' | 'custom'
export type ErrorKindFilter =
  | 'all'
  | 'quota'
  | 'rate_limit'
  | 'auth'
  | 'not_ready'
  | 'unavailable'
  | 'invalid_request'
  | 'model_not_available'

export const REQUEST_FILTERS: RequestFilter[] = ['all', 'ok', 'incomplete', 'error', 'canceled']
export const ERROR_KINDS: ErrorKindFilter[] = [
  'all', 'quota', 'rate_limit', 'auth', 'not_ready',
  'unavailable', 'invalid_request', 'model_not_available',
]
export const TIME_RANGES: TimeRange[] = ['all', '1h', '24h', '7d', 'custom']

export type UrlFilters = {
  requestFilter: RequestFilter
  requestId: string
  accountFilter: string
  apiKeyFilter: string
  modelFilter: string
  providerFilter: string
  streamFilter: StreamFilter
  errorKind: ErrorKindFilter
  timeRange: TimeRange
  customRange: DateRangeValue | null
}

/** Request-log filters from the URL (?status=&account=&api_key=&model=&error_kind=&stream=&id=&range=&from=&to=). */
export function parseLogsUrl(params: URLSearchParams): UrlFilters {
  const pick = <T extends string>(value: string | null, allowed: T[], fallback: T) =>
    (allowed as string[]).includes(value ?? '') ? (value as T) : fallback
  const start = isoToDateValue(params.get('from'))
  const end = isoToDateValue(params.get('to'))
  const custom = start && end ? { start, end } : null
  const stream = params.get('stream')
  return {
    requestFilter: pick(params.get('status'), REQUEST_FILTERS, 'all'),
    requestId: params.get('id') ?? '',
    accountFilter: params.get('account') ?? '',
    apiKeyFilter: params.get('api_key') ?? '',
    modelFilter: params.get('model') ?? '',
    providerFilter: params.get('provider') ?? '',
    streamFilter:
      stream === 'stream' || stream === 'true'
        ? 'stream'
        : stream === 'sync' || stream === 'false'
          ? 'sync'
          : 'all',
    errorKind: pick(params.get('error_kind'), ERROR_KINDS, 'all'),
    timeRange: custom ? 'custom' : pick(params.get('range'), TIME_RANGES, '1h'),
    customRange: custom,
  }
}

export function buildLogsUrl(filters: UrlFilters): string {
  const params = new URLSearchParams()
  if (filters.requestFilter !== 'all') params.set('status', filters.requestFilter)
  if (filters.requestId) params.set('id', filters.requestId)
  if (filters.accountFilter) params.set('account', filters.accountFilter)
  if (filters.apiKeyFilter) params.set('api_key', filters.apiKeyFilter)
  if (filters.modelFilter) params.set('model', filters.modelFilter)
  if (filters.providerFilter) params.set('provider', filters.providerFilter)
  if (filters.streamFilter !== 'all') params.set('stream', filters.streamFilter)
  if (filters.errorKind !== 'all') params.set('error_kind', filters.errorKind)
  const from =
    filters.timeRange === 'custom'
      ? dateValueToISO(filters.customRange?.start)
      : undefined
  const to =
    filters.timeRange === 'custom'
      ? dateValueToISO(filters.customRange?.end, true)
      : undefined
  if (from && to) {
    params.set('from', from)
    params.set('to', to)
  } else if (filters.timeRange !== '1h') {
    params.set('range', filters.timeRange)
  }
  return params.toString()
}

export function rangeFromPreset(preset: TimeRange): { from?: string; to?: string } {
  if (preset === 'all' || preset === 'custom') return {}
  const now = new Date()
  const from = new Date(now)
  if (preset === '1h') from.setHours(from.getHours() - 1)
  if (preset === '24h') from.setHours(from.getHours() - 24)
  if (preset === '7d') from.setDate(from.getDate() - 7)
  return { from: from.toISOString(), to: now.toISOString() }
}

/** Cheap page fingerprint so quiet polls skip setState when nothing moved. */
export function runtimeListKey(items: RuntimeLogEntry[]): string {
  if (!items.length) return '0'
  const head = items[0]
  const tail = items[items.length - 1]
  return `${items.length}:${head.id}:${head.time}:${tail.id}:${tail.time}`
}

export function statusColor(status?: string): 'success' | 'warning' | 'danger' | 'default' {
  if (status === 'ok') return 'success'
  if (
    status === 'streaming' ||
    status === 'started' ||
    status === 'incomplete' ||
    status === 'failover'
  )
    return 'warning'
  if (status === 'error' || status === 'canceled') return 'danger'
  return 'default'
}

export function runtimeLevelColor(
  level?: string,
): 'success' | 'warning' | 'danger' | 'default' {
  if (level === 'error') return 'danger'
  if (level === 'warn') return 'warning'
  if (level === 'info') return 'success'
  return 'default'
}
