import { api } from './client'

export type UpdateAgentStatus = {
  protocol_version?: number
  available: boolean
  staged_update?: boolean
  state: string
  job_id?: string
  current_version?: string
  target_version?: string
  backup_path?: string
  error?: string
  started_at?: string
  finished_at?: string
  source?: string
  github_repository?: string
  image_repository?: string
  source_configurable?: boolean
  same_version_refresh?: boolean
  allow_downgrade?: boolean
}

export type UpdatePreparationStatus = {
  job_id: string
  agent_job_id?: string
  state: string
  current_version?: string
  target_version?: string
  source?: string
  backup_path?: string
  error?: string
  started_at?: string
  finished_at?: string
}

export type UpdateSourceOption = {
  id: string
  label: string
  github_repository: string
  image_repository: string
}

export type SystemUpdateInfo = {
  current_version: string
  next_version?: string
  same_version?: boolean
  skipped_versions?: string[]
  rollback_versions?: Array<{
    tag_name: string
    name?: string
    body?: string
    target_commitish?: string
    published_at?: string
    html_url?: string
  }>
  recent_releases?: Array<{
    tag_name: string
    name?: string
    body?: string
    target_commitish?: string
    published_at?: string
    html_url?: string
  }>
  has_update: boolean
  managed: boolean
  cached: boolean
  source?: string
  github_repository?: string
  image_repository?: string
  source_configurable?: boolean
  sources?: UpdateSourceOption[]
  warning?: string
  release?: {
    tag_name: string
    name?: string
    body?: string
    target_commitish?: string
    published_at?: string
    html_url?: string
  }
  agent: UpdateAgentStatus
  update?: UpdatePreparationStatus
}

export type ReliabilitySettings = {
  circuit: {
    auth: number
    quota: number
    not_ready: number
    rate_limit: number
    unavailable: number
    default: number
    window_seconds: number
  }
  retry: {
    rate_limit: number
    timeout: number
    unavailable: number
    auth: number
    quota: number
    default: number
  }
  wall_clock_seconds: number
}

export type RoutingHealth = {
  circuit_policy?: ReliabilitySettings['circuit']
  retry_policy?: ReliabilitySettings['retry']
  wall_clock_seconds?: number
  adaptive?: Array<{
    key: string
    error_ema: number
    latency_ema_ms: number
    samples: number
    updated_at?: string
  }>
  circuits?: Array<{
    key: string
    count: number
    reset_at?: string
  }>
}

export type SystemSettings = {
  cross_provider_model_pool: boolean
  checkin_disabled_accounts: boolean
  proxy_url: string
  routing_strategy: 'weighted-round-robin' | 'fill-first' | 'fefo' | 'least-busy' | 'adaptive'
  aggregation_strategy_override: boolean
  workbuddy_checkin_time: string
  checkin_times: Record<string, string>
  timezone: string
  session_affinity?: {
    ttl_seconds?: number
    capacity?: number
    bindings?: number
    hits?: number
    misses?: number
    escapes?: number
    rebindings?: number
    last_escape_at?: string
    last_escape_reason?: string
    last_miss_reason?: string
  }
  reliability?: ReliabilitySettings
  routing_health?: RoutingHealth
}

export type StartUpdateResult = {
  job_id: string
  current_version?: string
  target_version?: string
  backup?: {
    name: string
    created_at: string
  }
}

export function fetchSystemUpdate(force = false) {
  return api<SystemUpdateInfo>(`/api/system/update${force ? '?force=1' : ''}`)
}

export function setSystemUpdateSource(source: string) {
  return api<{ source: string; github_repository: string; image_repository: string; sources: UpdateSourceOption[] }>('/api/system/update/source', {
    method: 'PUT',
    body: JSON.stringify({ source }),
  })
}

export function fetchSystemSettings() {
  return api<SystemSettings>('/api/system/settings')
}

export function updateSystemSettings(input: {
  cross_provider_model_pool?: boolean
  checkin_disabled_accounts?: boolean
  routing_strategy?: SystemSettings['routing_strategy']
  aggregation_strategy_override?: boolean
  proxy_url?: string
  workbuddy_checkin_time?: string
  checkin_times?: Record<string, string>
  reliability?: ReliabilitySettings
}) {
  return api<SystemSettings>('/api/system/settings', {
    method: 'PATCH',
    body: JSON.stringify(input),
  })
}

export function startSystemUpdate() {
  return api<StartUpdateResult>('/api/system/update/prepare', { method: 'POST', body: '{}' })
}

export function applyPreparedSystemUpdate() {
  return api<StartUpdateResult>('/api/system/update/apply', { method: 'POST', body: '{}' })
}

export function cancelSystemUpdate() {
  return api<{ ok: boolean }>('/api/system/update/cancel', { method: 'POST', body: '{}' })
}

export function rollbackSystemUpdate(version: string) {
  return api<StartUpdateResult>('/api/system/update/rollback', { method: 'POST', body: JSON.stringify({ version }) })
}

export type SystemResources = {
  sampled_at: string
  server: {
    pid: number
    rss_bytes: number
    heap_bytes?: number
    goroutines?: number
    cpu_percent: number
  }
  workers: Array<{
    account_id: string
    label?: string
    pid: number
    rss_bytes: number
    cpu_percent: number
  }>
  total_rss_bytes: number
}

export function fetchSystemResources() {
  return api<SystemResources>('/api/system/resources')
}
