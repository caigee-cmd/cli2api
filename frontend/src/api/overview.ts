import { api, apiFetch, ApiError, readAPIResponse } from './client'
import { parseFrame, splitFrames } from './sse'
import type { CheckinRecord, ModelCoverageReport, Overview } from './types'

export function fetchOverviewSummary(keyOverride?: string) {
  return api<Overview>('/api/overview/summary', {}, keyOverride)
}

export function fetchAccounts(refresh = false) {
  return api<{ object?: string; data?: NonNullable<Overview['accounts']> }>(
    `/api/accounts?refresh=${refresh ? '1' : '0'}`,
  )
}

// Read-only reconciliation of the public catalog and each account's last
// catalog snapshot. It never blocks a request; it only makes gaps visible.
export function fetchModelCoverage() {
  return api<ModelCoverageReport>('/api/models/coverage')
}

export function startDeviceLogin(accountId?: string, loginMethod?: string, startURL?: string) {
  if (!accountId) throw new Error('account id required')
  const body: Record<string, string> = {}
  if (loginMethod) body.login_method = loginMethod
  if (startURL) body.start_url = startURL
  return api<{ authUrl?: string; status?: string; message?: string }>(`/api/accounts/${encodeURIComponent(accountId)}/login/device`, {
    method: 'POST',
    body: JSON.stringify(body),
  })
}

export function fetchLoginStatus(accountId?: string) {
  if (!accountId) throw new Error('account id required')
  return api<{ login?: any }>(`/api/accounts/${encodeURIComponent(accountId)}/login/status`)
}

export function completeLoginCallback(accountId: string, callbackUrl: string) {
  if (!accountId) throw new Error('account id required')
  return api(`/api/accounts/${encodeURIComponent(accountId)}/login/callback`, {
    method: 'POST',
    body: JSON.stringify({ callback_url: callbackUrl }),
  })
}

export function loginWithPat(pat: string, accountId?: string) {
  if (!accountId) throw new Error('account id required')
  return api(`/api/accounts/${encodeURIComponent(accountId)}/login/pat`, {
    method: 'POST',
    body: JSON.stringify({ pat }),
  })
}

export type ModelPagination = {
  page: number
  page_size: number
  total: number
  total_pages: number
  has_next: boolean
}

export type ModelsResponse = {
  data?: Overview['models']
  pagination?: ModelPagination
  catalog_refreshing?: boolean
}

type ModelFetchOptions = {
  page?: number
  pageSize?: number
  /** Keep provider rows whose id is already an aggregation member. */
  keepMembers?: boolean
  /**
   * upstream = raw provider catalog before enabled_models filtering.
   * allowed (default) = gateway-allowed catalog after operator settings.
   */
  catalog?: 'upstream' | 'allowed'
}

type ModelsMemoryEntry = {
  data: ModelsResponse
  at: number
  pending?: Promise<ModelsResponse>
}

const modelsMemoryTTL = 30_000
const modelsMemoryCache = new Map<string, ModelsMemoryEntry>()

function modelsMemoryKey(accountId?: string, view?: 'regional', options?: ModelFetchOptions) {
  const page = options?.page != null ? String(options.page) : ''
  const pageSize = options?.pageSize != null ? String(options.pageSize) : ''
  return [
    `${accountId || '*'}@${view || 'merged'}${options?.keepMembers ? ':members' : ''}@${options?.catalog || 'allowed'}`,
    `${page}x${pageSize}`,
  ].join('@')
}

function isPaged(options?: ModelFetchOptions) {
  return options?.page != null || options?.pageSize != null
}

export function fetchModels(accountId?: string, refresh = false, view?: 'regional', options?: ModelFetchOptions) {
  const q = new URLSearchParams()
  if (refresh) q.set('refresh', '1')
  if (accountId) q.set('account', accountId)
  if (view) q.set('view', view)
  if (options?.page != null) q.set('page', String(options.page))
  if (options?.pageSize != null) q.set('page_size', String(options.pageSize))
  if (options?.keepMembers) q.set('keep_members', '1')
  if (options?.catalog) q.set('catalog', options.catalog)
  const query = q.toString()
  return api<ModelsResponse>(`/api/models${query ? `?${query}` : ''}`)
}

export function fetchModelsCached(accountId?: string, view?: 'regional', options?: ModelFetchOptions) {
  const key = modelsMemoryKey(accountId, view, options)
  const cached = modelsMemoryCache.get(key)
  if (cached && Date.now() - cached.at < modelsMemoryTTL) {
    return Promise.resolve(cached.data)
  }
  if (cached?.pending) return cached.pending
  const pending = fetchModels(accountId, false, view, options).then((data) => {
    modelsMemoryCache.set(key, { data, at: Date.now() })
    return data
  }).finally(() => {
    const current = modelsMemoryCache.get(key)
    if (current?.pending === pending) {
      modelsMemoryCache.set(key, { data: current.data, at: current.at })
    }
  })
  modelsMemoryCache.set(key, { data: cached?.data || {}, at: cached?.at || 0, pending })
  return pending
}

export function reloadModels(accountId?: string, view?: 'regional', options?: ModelFetchOptions) {
  const key = modelsMemoryKey(accountId, view, options)
  modelsMemoryCache.delete(key)
  return fetchModels(accountId, false, view, options).then((data) => {
    if (!isPaged(options)) modelsMemoryCache.set(key, { data, at: Date.now() })
    return data
  })
}

/**
 * While the backend fills missing L0 catalogs in the background, re-read the
 * pool list until the refresh settles. Returns a stop function.
 */
export function watchModelsRefresh(
  onData: (data: ModelsResponse) => void,
  accountId?: string,
  view?: 'regional',
  options?: ModelFetchOptions,
) {
  let stopped = false
  let timer: number | undefined
  const tick = async (attempt: number) => {
    if (stopped || attempt >= 20) return
    await new Promise<void>((resolve) => {
      timer = window.setTimeout(resolve, 1500)
    })
    if (stopped) return
    try {
      const data = await reloadModels(accountId, view, options)
      if (stopped) return
      onData(data)
      if (data.catalog_refreshing) void tick(attempt + 1)
    } catch {
      // Keep the last good list; the operator can still refresh manually.
    }
  }
  void tick(0)
  return () => {
    stopped = true
    if (timer != null) window.clearTimeout(timer)
  }
}

export function refreshModels(accountId?: string, view?: 'regional', options?: ModelFetchOptions) {
  const key = modelsMemoryKey(accountId, view, options)
  modelsMemoryCache.delete(key)
  return fetchModels(accountId, true, view, options).then((data) => {
    if (!isPaged(options)) {
      modelsMemoryCache.set(key, { data, at: Date.now() })
    }
    return data
  })
}

/** Force-reload the shared upstream display catalog after account status updates. */
export function refreshDisplayCatalog() {
  modelsMemoryCache.clear()
  return api<{ synced_at?: string; stale?: boolean; last_error?: string }>('/api/model-catalog', {
    method: 'POST',
  })
}

export function pullAccountOverage(accountId: string) {
  return api<NonNullable<Overview['accounts']>[number]>(`/api/accounts/${encodeURIComponent(accountId)}/overage`)
}

export function setAccountOverage(accountId: string, enabled: boolean) {
  return api<NonNullable<Overview['accounts']>[number]>(`/api/accounts/${encodeURIComponent(accountId)}/overage`, {
    method: 'POST',
    body: JSON.stringify({ enabled }),
  })
}

export function refreshAccount(accountId: string, options?: { quota?: boolean }) {
  if (!accountId) throw new Error('account id required')
  const query = options?.quota ? '?quota=1' : ''
  return api(`/api/accounts/${encodeURIComponent(accountId)}/refresh${query}`, {
    method: 'POST',
    body: '{}',
  })
}

export type ModelProbeAccountResult = {
  account_id: string
  provider?: string
  region?: string
  ok: boolean
  status?: number
  code?: string
  kind?: string
  message?: string
  latency_ms: number
}

export type ModelProbeResult = {
  model: string
  ok: boolean
  account_id?: string
  provider?: string
  status?: number
  code?: string
  kind?: string
  message?: string
  latency_ms: number
  attempt_count?: number
  accounts?: ModelProbeAccountResult[]
}

export type ModelProbeResponse = {
  results: ModelProbeResult[]
  summary: { total: number; passed: number; failed: number; skipped: number }
  elapsed_ms: number
}

/** Send one minimal token request per model to verify real availability. */
export function checkModels(models?: string[]) {
  return api<ModelProbeResponse>('/api/models/check', {
    method: 'POST',
    body: JSON.stringify(models?.length ? { models } : {}),
  })
}

export function testChat(model: string, content: string, accountId?: string) {
  const headers: Record<string, string> = {}
  if (accountId) headers['X-Qoder-Account'] = accountId
  return api('/api/chat', {
    method: 'POST',
    headers,
    body: JSON.stringify({
      model,
      stream: false,
      messages: [{ role: 'user', content }],
    }),
  })
}


export type RawApiFormat = 'chat' | 'messages' | 'responses'

/** Build a minimal non-streaming body for the selected public API format. */
export function buildRawPayload(format: RawApiFormat, model: string, content: string) {
  const text = content || '只回复OK'
  if (format === 'responses') {
    return { model, input: text, stream: false }
  }
  if (format === 'messages') {
    return {
      model,
      max_tokens: 1024,
      stream: false,
      messages: [{ role: 'user', content: text }],
    }
  }
  return {
    model,
    stream: false,
    messages: [{ role: 'user', content: text }],
  }
}

/** POST to a public /v1 route (chat completions, messages, or responses). */
export async function testRawApi(path: string, body: unknown, accountId: string | undefined, clientKey: string, format: RawApiFormat) {
  const url = new URL(path, window.location.origin)
  if (url.origin !== window.location.origin) throw new Error('The API test requires a local gateway endpoint')
  const headers: Record<string, string> = {}
  if (accountId) headers['X-Qoder-Account'] = accountId
  const key = clientKey.trim()
  if (format === 'messages') {
    headers['anthropic-version'] = '2023-06-01'
    if (key) headers['x-api-key'] = key
  }
  const response = await apiFetch(url.pathname, {
    method: 'POST',
    headers,
    body: JSON.stringify(body),
    redirect: 'error',
  }, format === 'messages' && key ? '' : key || undefined)
  const data = await readAPIResponse<unknown>(response)
  if (!data || typeof data !== 'object') {
    throw new ApiError('Expected a JSON response from the gateway', response.status, 'invalid_response', response.headers.get('X-Request-Id') || undefined)
  }
  return { data, status: response.status, requestId: response.headers.get('X-Request-Id') || '' }
}

export type StreamChatContentPart =
  | { type: 'text'; text: string }
  | { type: 'image_url'; image_url: { url: string } }

export type StreamChatMessage = {
  role: 'user' | 'assistant' | 'system' | 'tool'
  content: string | StreamChatContentPart[]
  name?: string
  tool_call_id?: string
  tool_calls?: StreamToolCall[]
  reasoning_content?: string
}

export type StreamToolCall = {
  index: number
  id?: string
  type?: string
  function?: {
    name?: string
    arguments?: string
  }
}

export type StreamChatUsage = {
  prompt_tokens?: number
  completion_tokens?: number
  total_tokens?: number
  /** Subscription credit spend when the upstream reports it. */
  credits?: number
  source?: string
}

export type StreamChatHandlers = {
  onContent?: (chunk: string, full: string) => void
  onReasoning?: (chunk: string, full: string) => void
  onToolCalls?: (toolCalls: StreamToolCall[]) => void
  onUsage?: (usage: StreamChatUsage) => void
  signal?: AbortSignal
}

function mergeToolCallDeltas(existing: StreamToolCall[], patches: unknown): StreamToolCall[] {
  if (!Array.isArray(patches)) return existing
  const next = new Map(existing.map((item) => [item.index, item]))
  let nextIndex = existing.length ? existing[existing.length - 1].index + 1 : 0
  for (const patch of patches) {
    if (!patch || typeof patch !== 'object') continue
    const raw = patch as Record<string, unknown>
    const index = raw.index ?? nextIndex
    if (typeof index !== 'number' || !Number.isSafeInteger(index) || index < 0) continue
    nextIndex = Math.max(nextIndex, index + 1)
    const previous = next.get(index)
    const target: StreamToolCall = { ...previous, index, function: { ...previous?.function } }
    if (typeof raw.id === 'string' && raw.id) target.id = raw.id
    if (typeof raw.type === 'string' && raw.type) target.type = raw.type
    const fn = raw.function
    if (fn && typeof fn === 'object') {
      const fnRaw = fn as Record<string, unknown>
      const targetFunction = target.function ??= {}
      if (typeof fnRaw.name === 'string' && fnRaw.name) targetFunction.name = fnRaw.name
      if (typeof fnRaw.arguments === 'string' && fnRaw.arguments) {
        targetFunction.arguments = (targetFunction.arguments || '') + fnRaw.arguments
      }
    }
    next.set(index, target)
  }
  return [...next.values()].sort((a, b) => a.index - b.index)
}

function normalizeStreamMessages(content: string | StreamChatMessage[]): StreamChatMessage[] {
  if (typeof content === 'string') return [{ role: 'user', content }]
  return content
}

/** Streaming Chat Completions via console `/api/chat` (SSE). `content` may be a string or a messages array. */
export async function streamChat(
  model: string,
  content: string | StreamChatMessage[],
  accountId: string | undefined,
  handlers: StreamChatHandlers = {},
): Promise<string> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' }
  if (accountId) headers['X-Qoder-Account'] = accountId

  const messages = normalizeStreamMessages(content)

  const res = await apiFetch('/api/chat', {
    method: 'POST',
    headers,
    body: JSON.stringify({
      model,
      stream: true,
      messages,
    }),
    signal: handlers.signal,
  })

  if (!res.ok) await readAPIResponse(res)

  const requestId = res.headers.get('X-Request-Id') || undefined
  const incomplete = () => new ApiError('The stream ended before a complete response arrived', res.status, 'upstream_stream_incomplete', requestId)
  if (res.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase() !== 'text/event-stream') {
    await res.body?.cancel().catch(() => {})
    throw new ApiError('Expected an event stream from the gateway', res.status, 'invalid_response', requestId)
  }

  const reader = res.body?.getReader()
  if (!reader) throw incomplete()

  const decoder = new TextDecoder()
  let buffer = ''
  let full = ''
  let reasoning = ''
  let toolCalls: StreamToolCall[] = []
  let sawOutput = false

  const readUsageCredits = (raw: Record<string, unknown>): number | undefined => {
    for (const key of ['credits', 'credit', 'consumed_credits', 'ConsumedCredits'] as const) {
      const value = raw[key]
      if (typeof value === 'number' && Number.isFinite(value)) return value
    }
    return undefined
  }

  const consumeFrame = (frame: string) => {
    const { event, data } = parseFrame(frame)
    const payload = data?.trim() || ''
    if (!payload && event !== 'error') return false
    if (payload === '[DONE]' && event !== 'error') {
      if (!sawOutput) throw incomplete()
      return true
    }
    let json
    try {
      json = JSON.parse(payload)
    } catch {
      if (event === 'error') throw new ApiError(payload || 'Stream failed', res.status, undefined, requestId)
      if (payload) throw new ApiError('The gateway returned an invalid stream event', res.status, 'invalid_response', requestId)
      return false
    }
    const error = json?.error
    if (error || event === 'error') {
      const message = typeof error === 'string' ? error : error?.message || json?.message || 'Stream failed'
      throw new ApiError(message, error?.status || res.status, error?.code, requestId)
    }
    const usageRaw = json?.usage
    if (usageRaw && typeof usageRaw === 'object') {
      const raw = usageRaw as Record<string, unknown>
      const usage: StreamChatUsage = {
        prompt_tokens: typeof raw.prompt_tokens === 'number' ? raw.prompt_tokens : undefined,
        completion_tokens: typeof raw.completion_tokens === 'number' ? raw.completion_tokens : undefined,
        total_tokens: typeof raw.total_tokens === 'number' ? raw.total_tokens : undefined,
        credits: readUsageCredits(raw),
        source: typeof raw.source === 'string' ? raw.source : undefined,
      }
      handlers.onUsage?.(usage)
    }
    const delta = json?.choices?.[0]?.delta
    if (!delta || typeof delta !== 'object') return false
    for (const contentDelta of [delta.content, delta.refusal]) {
      if (typeof contentDelta !== 'string' || !contentDelta) continue
      sawOutput = true
      full += contentDelta
      handlers.onContent?.(contentDelta, full)
    }
    const reasoningDelta = delta.reasoning_content
    if (typeof reasoningDelta === 'string' && reasoningDelta) {
      sawOutput = true
      reasoning += reasoningDelta
      handlers.onReasoning?.(reasoningDelta, reasoning)
    }
    if (delta.tool_calls) {
      toolCalls = mergeToolCallDeltas(toolCalls, delta.tool_calls)
      sawOutput ||= toolCalls.some((call) => Boolean(call.function?.name))
      handlers.onToolCalls?.(toolCalls)
    }
    return false
  }

  try {
    while (true) {
      const { done, value } = await reader.read()
      buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
      const { frames, rest } = splitFrames(buffer)
      buffer = rest
      for (const frame of frames) {
        if (consumeFrame(frame)) return full
      }
      if (done) throw incomplete()
    }
  } finally {
    await reader.cancel().catch(() => {})
    reader.releaseLock()
  }
}


export type ProviderDescriptor = {
  id: string
  label: string
  runtime: string
  capabilities: {
    browser_login: boolean
    pat_login: boolean
    import_export: boolean
  }
  regions: Array<{ id: string; label: string; checkin?: { timezone: string } }>
  default_region: string
}

export function fetchProviders() {
  return api<{ data?: ProviderDescriptor[] }>('/api/providers')
}

type ProvidersResponse = { data?: ProviderDescriptor[] }
let providersMemory: { data: ProvidersResponse; at: number } | null = null
let providersPending: Promise<ProvidersResponse> | null = null
const PROVIDERS_TTL_MS = 5 * 60_000

/**
 * Provider descriptors are fixed for a server process (registered at boot).
 * Share one request across pages/modals for a few minutes instead of
 * re-fetching the registry on every navigation.
 */
export function fetchProvidersCached() {
  if (providersMemory && Date.now() - providersMemory.at < PROVIDERS_TTL_MS) {
    return Promise.resolve(providersMemory.data)
  }
  if (providersPending) return providersPending
  providersPending = fetchProviders()
    .then((data) => {
      providersMemory = { data, at: Date.now() }
      return data
    })
    .finally(() => {
      providersPending = null
    })
  return providersPending
}

export function createAccount(
  name: string,
  provider = 'qoder',
  region = 'global',
  options?: {
    max_inflight?: number
    priority?: number
    workbuddy_auto_checkin?: boolean
    workbuddy_checkin_time?: string
    auto_checkin?: boolean
    checkin_time?: string
    proxy_url?: string
    available_start?: string
    available_end?: string
    available_timezone?: string
    available_days?: string
  },
) {
  return api('/api/accounts', {
    method: 'POST',
    body: JSON.stringify({
      name,
      provider,
      region,
      enabled: true,
      max_inflight: options?.max_inflight ?? 4,
      priority: options?.priority ?? 50,
      workbuddy_auto_checkin: options?.workbuddy_auto_checkin,
      workbuddy_checkin_time: options?.workbuddy_checkin_time,
      auto_checkin: options?.auto_checkin,
      checkin_time: options?.checkin_time,
      proxy_url: options?.proxy_url,
      available_start: options?.available_start,
      available_end: options?.available_end,
      available_timezone: options?.available_timezone,
      available_days: options?.available_days,
    }),
  })
}

export function checkinAccount(accountId: string) {
  return api<{ last_checkin_status?: string; last_checkin_msg?: string; last_checkin_at?: string }>(
    `/api/accounts/${encodeURIComponent(accountId)}/checkin`,
    { method: 'POST', body: '{}' },
  )
}

// Clears the live cooldown. Without a model it drops the account-wide
// cooldown and every model cooldown; with one it drops only that model's.
export function clearAccountCooldown(accountId: string, model?: string) {
  return api<unknown>(`/api/accounts/${encodeURIComponent(accountId)}/clear-cooldown`, {
    method: 'POST',
    body: JSON.stringify(model ? { model } : {}),
  })
}

export type StudentCreditResult = {
  status: string
  message: string
  reward_credits?: number
}

export function claimStudentCredit(accountId: string) {
  return api<StudentCreditResult>(`/api/accounts/${encodeURIComponent(accountId)}/student-credit`, {
    method: 'POST',
    body: '{}',
  })
}

export type CheckinAllResult = {
  account_id: string
  provider: string
  region: string
  status: string
  message?: string
}

export function checkinAll(input?: { force?: boolean; include_disabled?: boolean }) {
  return api<{ object?: string; data?: CheckinAllResult[] }>('/api/accounts/checkin-all', {
    method: 'POST',
    body: JSON.stringify(input || {}),
  })
}

	export function fetchCheckinRecords(accountId: string) {
  return api<{ object?: string; data?: CheckinRecord[] }>(`/api/accounts/${encodeURIComponent(accountId)}/checkins`)
}

export function updateAccount(accountId: string, input: Record<string, unknown>) {
  return api(`/api/accounts/${encodeURIComponent(accountId)}`, { method: 'PATCH', body: JSON.stringify(input) })
}

export type UsageQueryView = {
  enabled: boolean
  template: string
  script?: string
  user_id?: string
  has_access_token?: boolean
  timeout_seconds?: number
}

export function fetchUsageQuery(accountId: string) {
  return api<UsageQueryView>(`/api/accounts/${encodeURIComponent(accountId)}/usage-query`)
}

export function saveUsageQuery(accountId: string, input: Record<string, unknown>) {
  return api<UsageQueryView>(`/api/accounts/${encodeURIComponent(accountId)}/usage-query`, {
    method: 'PUT',
    body: JSON.stringify(input),
  })
}

export function deleteAccount(accountId: string) {
  return api(`/api/accounts/${encodeURIComponent(accountId)}`, { method: 'DELETE' })
}

export function importAccount(bundle: Record<string, unknown>) {
  return api('/api/accounts/import', { method: 'POST', body: JSON.stringify(bundle) })
}

export function exportAccount(accountId: string) {
  return api<Record<string, unknown>>(`/api/accounts/${encodeURIComponent(accountId)}/export`)
}

export type AccountBundle = {
  format: string
  version: number
  exported_at: string
  count: number
  accounts: AccountBundleEntry[]
}

export type AccountBundleEntry = {
  name: string
  provider: string
  region: string
  auth_type?: string
  enabled: boolean
  max_inflight: number
  priority: number
  enabled_models?: string[]
  models_restricted?: boolean
  auto_checkin?: boolean
  checkin_time?: string
  workbuddy_auto_checkin?: boolean
  workbuddy_checkin_time?: string
  proxy_url?: string
  credential?: {
    format: string
    credential?: unknown
    user_blob?: string
    machine_id?: string
  }
}

export type AccountImportResult = {
  object?: string
  succeeded?: number
  failed?: number
  data?: unknown[]
  errors?: Array<{ index?: number; name?: string; message?: string }>
}

export function exportAccountBundle() {
  return api<AccountBundle>('/api/accounts/export')
}

export function importAccountBundle(bundle: AccountBundle) {
  return api<AccountImportResult>('/api/accounts/import/bundle', { method: 'POST', body: JSON.stringify(bundle) })
}
