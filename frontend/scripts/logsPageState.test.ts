import assert from 'node:assert/strict'
import {
  buildLogsUrl,
  parseLogsUrl,
  rangeFromPreset,
  runtimeListKey,
  statusColor,
  runtimeLevelColor,
  REQUEST_FILTERS,
  ERROR_KINDS,
  TIME_RANGES,
} from '../src/lib/logsPageState.ts'
import type { RuntimeLogEntry } from '../src/api/logs.ts'

function run(name: string, fn: () => void | Promise<void>) {
  try {
    const result = fn()
    if (result && typeof (result as Promise<void>).then === 'function') {
      return (result as Promise<void>).then(
        () => console.log(`ok  ${name}`),
        (error: unknown) => { console.error(`FAIL ${name}`); throw error },
      )
    }
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

// ---------------------------------------------------------------------------
// parseLogsUrl
// ---------------------------------------------------------------------------
run('parseLogsUrl defaults: empty params → 1h, all filters', () => {
  const result = parseLogsUrl(new URLSearchParams())
  assert.equal(result.requestFilter, 'all')
  assert.equal(result.timeRange, '1h')
  assert.equal(result.streamFilter, 'all')
  assert.equal(result.errorKind, 'all')
  assert.equal(result.requestId, '')
  assert.equal(result.customRange, null)
})

run('parseLogsUrl rejects unknown status value', () => {
  const result = parseLogsUrl(new URLSearchParams('status=bogus'))
  assert.equal(result.requestFilter, 'all')
})

run('parseLogsUrl accepts known status values', () => {
  for (const status of REQUEST_FILTERS.filter((f) => f !== 'all')) {
    const r = parseLogsUrl(new URLSearchParams(`status=${status}`))
    assert.equal(r.requestFilter, status, `expected requestFilter=${status}`)
  }
})

run('parseLogsUrl stream=true maps to stream', () => {
  assert.equal(parseLogsUrl(new URLSearchParams('stream=true')).streamFilter, 'stream')
  assert.equal(parseLogsUrl(new URLSearchParams('stream=stream')).streamFilter, 'stream')
})

run('parseLogsUrl stream=false maps to sync', () => {
  assert.equal(parseLogsUrl(new URLSearchParams('stream=false')).streamFilter, 'sync')
  assert.equal(parseLogsUrl(new URLSearchParams('stream=sync')).streamFilter, 'sync')
})

run('parseLogsUrl custom range: valid from+to → custom timeRange', () => {
  const params = new URLSearchParams('from=2024-01-01T00:00:00Z&to=2024-01-02T00:00:00Z')
  const result = parseLogsUrl(params)
  assert.equal(result.timeRange, 'custom')
  assert.ok(result.customRange !== null)
})

run('parseLogsUrl custom range: missing to → non-custom, keeps range preset', () => {
  const params = new URLSearchParams('from=2024-01-01T00:00:00Z&range=7d')
  const result = parseLogsUrl(params)
  assert.equal(result.timeRange, '7d')
  assert.equal(result.customRange, null)
})

run('parseLogsUrl rejects unknown error_kind', () => {
  const result = parseLogsUrl(new URLSearchParams('error_kind=bad_value'))
  assert.equal(result.errorKind, 'all')
})

run('parseLogsUrl passes through known error_kind values', () => {
  for (const kind of ERROR_KINDS.filter((k) => k !== 'all')) {
    const r = parseLogsUrl(new URLSearchParams(`error_kind=${kind}`))
    assert.equal(r.errorKind, kind, `expected errorKind=${kind}`)
  }
})

run('parseLogsUrl passes account, api_key, model, provider through', () => {
  const result = parseLogsUrl(new URLSearchParams('account=acc-1&api_key=key-2&model=gpt-4&provider=qoder'))
  assert.equal(result.accountFilter, 'acc-1')
  assert.equal(result.apiKeyFilter, 'key-2')
  assert.equal(result.modelFilter, 'gpt-4')
  assert.equal(result.providerFilter, 'qoder')
})

// ---------------------------------------------------------------------------
// buildLogsUrl
// ---------------------------------------------------------------------------
run('buildLogsUrl omits default values from URL string', () => {
  const result = buildLogsUrl({
    requestFilter: 'all',
    requestId: '',
    accountFilter: '',
    apiKeyFilter: '',
    modelFilter: '',
    providerFilter: '',
    streamFilter: 'all',
    errorKind: 'all',
    timeRange: '1h',
    customRange: null,
  })
  assert.equal(result, '')
})

run('buildLogsUrl encodes non-default values', () => {
  const result = buildLogsUrl({
    requestFilter: 'error',
    requestId: 'req-123',
    accountFilter: 'acc-1',
    apiKeyFilter: '',
    modelFilter: 'gpt-4',
    providerFilter: '',
    streamFilter: 'stream',
    errorKind: 'quota',
    timeRange: '7d',
    customRange: null,
  })
  const params = new URLSearchParams(result)
  assert.equal(params.get('status'), 'error')
  assert.equal(params.get('id'), 'req-123')
  assert.equal(params.get('account'), 'acc-1')
  assert.equal(params.get('model'), 'gpt-4')
  assert.equal(params.get('stream'), 'stream')
  assert.equal(params.get('error_kind'), 'quota')
  assert.equal(params.get('range'), '7d')
})

run('buildLogsUrl ↔ parseLogsUrl round-trip for all filters', () => {
  const filters = {
    requestFilter: 'ok' as const,
    requestId: 'rid-99',
    accountFilter: 'acc-42',
    apiKeyFilter: 'key-7',
    modelFilter: 'claude-3',
    providerFilter: 'anthropic',
    streamFilter: 'sync' as const,
    errorKind: 'rate_limit' as const,
    timeRange: '24h' as const,
    customRange: null,
  }
  const url = buildLogsUrl(filters)
  const parsed = parseLogsUrl(new URLSearchParams(url))
  assert.equal(parsed.requestFilter, filters.requestFilter)
  assert.equal(parsed.requestId, filters.requestId)
  assert.equal(parsed.accountFilter, filters.accountFilter)
  assert.equal(parsed.apiKeyFilter, filters.apiKeyFilter)
  assert.equal(parsed.modelFilter, filters.modelFilter)
  assert.equal(parsed.providerFilter, filters.providerFilter)
  assert.equal(parsed.streamFilter, filters.streamFilter)
  assert.equal(parsed.errorKind, filters.errorKind)
  assert.equal(parsed.timeRange, filters.timeRange)
})

// ---------------------------------------------------------------------------
// rangeFromPreset
// ---------------------------------------------------------------------------
run('rangeFromPreset all → empty object', () => {
  const result = rangeFromPreset('all')
  assert.deepEqual(result, {})
})

run('rangeFromPreset custom → empty object', () => {
  const result = rangeFromPreset('custom')
  assert.deepEqual(result, {})
})

run('rangeFromPreset 1h produces from ~60 min ago and to ≈ now', () => {
  const before = Date.now()
  const result = rangeFromPreset('1h')
  const after = Date.now()
  assert.ok(typeof result.from === 'string')
  assert.ok(typeof result.to === 'string')
  const fromMs = new Date(result.from!).getTime()
  const toMs = new Date(result.to!).getTime()
  assert.ok(toMs >= before && toMs <= after + 100, 'to should be ~now')
  assert.ok(toMs - fromMs >= 3590_000 && toMs - fromMs <= 3610_000, '1h range ≈ 3600s')
})

run('rangeFromPreset 24h produces from ~24h ago', () => {
  const result = rangeFromPreset('24h')
  const diff = new Date(result.to!).getTime() - new Date(result.from!).getTime()
  assert.ok(diff >= 86390_000 && diff <= 86410_000, '24h range ≈ 86400s')
})

run('rangeFromPreset 7d produces from ~7 days ago', () => {
  const result = rangeFromPreset('7d')
  const diff = new Date(result.to!).getTime() - new Date(result.from!).getTime()
  const sevenDays = 7 * 86400_000
  assert.ok(diff >= sevenDays - 10_000 && diff <= sevenDays + 10_000, '7d range ≈ 604800s')
})

// ---------------------------------------------------------------------------
// runtimeListKey
// ---------------------------------------------------------------------------
run('runtimeListKey empty list → "0"', () => {
  assert.equal(runtimeListKey([]), '0')
})

run('runtimeListKey single item', () => {
  const item = { id: 'e1', time: '2024-01-01T00:00:00Z', level: 'info', message: 'hello' } as RuntimeLogEntry
  const key = runtimeListKey([item])
  assert.match(key, /^1:e1:/)
})

run('runtimeListKey changes when last item id changes', () => {
  const a = { id: 'e1', time: '2024-01-01T00:00:00Z', level: 'info', message: 'a' } as RuntimeLogEntry
  const b = { id: 'e2', time: '2024-01-01T00:00:01Z', level: 'info', message: 'b' } as RuntimeLogEntry
  const c = { id: 'e3', time: '2024-01-01T00:00:02Z', level: 'info', message: 'c' } as RuntimeLogEntry
  const k1 = runtimeListKey([a, b])
  const k2 = runtimeListKey([a, c])
  assert.notEqual(k1, k2)
})

run('runtimeListKey is stable when list does not change', () => {
  const items: RuntimeLogEntry[] = [
    { id: 'e1', time: '2024-01-01T00:00:00Z', level: 'info', message: 'x' } as RuntimeLogEntry,
    { id: 'e2', time: '2024-01-01T00:00:01Z', level: 'warn', message: 'y' } as RuntimeLogEntry,
  ]
  assert.equal(runtimeListKey(items), runtimeListKey([...items]))
})

// ---------------------------------------------------------------------------
// statusColor
// ---------------------------------------------------------------------------
run('statusColor maps ok → success', () => {
  assert.equal(statusColor('ok'), 'success')
})

run('statusColor maps error and canceled → danger', () => {
  assert.equal(statusColor('error'), 'danger')
  assert.equal(statusColor('canceled'), 'danger')
})

run('statusColor maps streaming/started/incomplete/failover → warning', () => {
  for (const s of ['streaming', 'started', 'incomplete', 'failover']) {
    assert.equal(statusColor(s), 'warning', `expected warning for ${s}`)
  }
})

run('statusColor falls back to default for unknown', () => {
  assert.equal(statusColor('unknown'), 'default')
  assert.equal(statusColor(undefined), 'default')
})

// ---------------------------------------------------------------------------
// runtimeLevelColor
// ---------------------------------------------------------------------------
run('runtimeLevelColor maps error → danger, warn → warning, info → success', () => {
  assert.equal(runtimeLevelColor('error'), 'danger')
  assert.equal(runtimeLevelColor('warn'), 'warning')
  assert.equal(runtimeLevelColor('info'), 'success')
  assert.equal(runtimeLevelColor('debug'), 'default')
  assert.equal(runtimeLevelColor(undefined), 'default')
})

// ---------------------------------------------------------------------------
// constant array completeness
// ---------------------------------------------------------------------------
run('REQUEST_FILTERS includes all, ok, incomplete, error, canceled', () => {
  for (const f of ['all', 'ok', 'incomplete', 'error', 'canceled']) {
    assert.ok(REQUEST_FILTERS.includes(f as never), `missing ${f}`)
  }
})

run('TIME_RANGES includes all, 1h, 24h, 7d, custom', () => {
  for (const r of ['all', '1h', '24h', '7d', 'custom']) {
    assert.ok(TIME_RANGES.includes(r as never), `missing ${r}`)
  }
})

console.log('all logsPageState tests passed')
