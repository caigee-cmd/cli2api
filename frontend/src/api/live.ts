import { api } from './client'

export type LiveAccount = { id: string; in_flight: number; max_inflight: number; enabled: boolean }

/** Account-pool slot projection — Stage-3 InflightLiveCard swaps mock workers onto this. */
export type LiveWorker = {
  id: string
  name: string
  provider: string
  busy: boolean
  in_flight: number
  max_inflight: number
  enabled: boolean
  rate_limited: boolean
  progress: number
  /** RFC3339 when the pool slot went busy (InFlight 0→1); omitted when idle. */
  started_at?: string
  /** Account last_error_kind — fallback for busy→idle fail routing. */
  last_error_kind?: string
}

/** Terminal request finish drained this /api/live poll (Done vs Failed fly-out). */
export type LiveCompletion = {
  /** Open request id — per-cell Done/Failed fly-out. */
  request_id?: string
  account_id: string
  /** ok | error | incomplete | canceled */
  status: string
}

/**
 * Selecting (选号) or bound occupancy request for InflightLiveCard.
 * status reuses request_logs RequestStatus* — not a new machine.
 */
export type LiveJob = {
  id: string
  name: string
  /** RequestStatus* from recorder (started while selecting / bound). */
  status: string
  /** RFC3339: queue = Prepare/Start; occupancy = Bind (slot entry). */
  started_at?: string
  /** Queue: dwell fly target. Occupancy: always set (cell owner). */
  account_id?: string
}

/** Active cooldown window from AccountView.DownUntil / model_cooldowns. */
export type LiveRateLimit = {
  id: string
  label: string
  account_id: string
  model?: string
  until: string
  remaining_ms: number
}

export type LiveSticky = {
  ttl_seconds: number
  capacity: number
  bindings: number
  hits: number
  misses: number
  escapes: number
  rebindings: number
  last_escape_at?: string
  last_escape_reason?: string
  last_miss_reason?: string
}

export type LiveSnapshot = {
  time: string
  in_flight: number
  capacity: number
  rpm: number
  accounts: LiveAccount[]
  /** Stage-3: map onto MockAccountSlot (busy / rate_limited / progress). */
  workers: LiveWorker[]
  /** Stage-3: map onto MockRateLimitWindow (remaining_ms; depth bands stay client-side). */
  rate_limits: LiveRateLimit[]
  sticky: LiveSticky
  /** Terminal finishes since last poll — InflightLiveCard routes fly-outs. */
  recent_completions?: LiveCompletion[]
  /** Prepare→Acquire 选号 (RequestStatusStarted / dwell). */
  queue?: LiveJob[]
  /** Bound open requests — one per concurrency cell (model + per-cell started_at). */
  occupancy?: LiveJob[]
}

export function fetchLive() {
  return api<LiveSnapshot>('/api/live')
}

function bit(on: boolean) {
  return on ? '1' : '0'
}

/** Who is waiting, who holds a slot, and which cooldowns exist.
 * Rate-limit remaining and the poll timestamp are left out: those move on
 * the frame clock and must not rebuild the queue. */
export function liveQueueKey(data: LiveSnapshot) {
  const workers = data.workers.map((worker) =>
    [worker.id, worker.name, worker.provider, worker.in_flight, worker.max_inflight, bit(worker.busy), bit(worker.rate_limited), bit(worker.enabled)].join(':'),
  ).join(',')
  const queue = (data.queue ?? []).map((job) =>
    [job.id, job.account_id ?? '', job.name, job.status, job.started_at ?? ''].join(':'),
  ).join(',')
  const occupancy = (data.occupancy ?? []).map((job) =>
    [job.id, job.account_id ?? '', job.name, job.status, job.started_at ?? ''].join(':'),
  ).join(',')
  const done = (data.recent_completions ?? []).map((item) =>
    [item.request_id ?? '', item.account_id, item.status].join(':'),
  ).join(',')
  const limits = data.rate_limits.map((limit) => limit.id).join(',')
  const sticky = data.sticky
  return [workers, queue, occupancy, done, limits, sticky.bindings, sticky.hits, sticky.misses].join('|')
}

/** Strip and account chips. Includes the rolling rpm and per-account counts. */
export function liveFrameKey(data: LiveSnapshot) {
  const accounts = data.accounts.map((account) =>
    [account.id, account.in_flight, account.max_inflight, bit(account.enabled)].join(':'),
  ).join(',')
  return [data.in_flight, data.capacity, data.rpm, accounts, liveQueueKey(data)].join('|')
}
