import type { AccountQuota, AccountQuotaWindow, Overview } from '@/api/types'
import type { AccountStateEvent } from '@/api/events'
import { accountScheduleClosed } from './schedule.ts'

export type AccountRow = NonNullable<Overview['accounts']>[number]
export type AccountState = 'disabled' | 'quota_exhausted' | 'cooling' | 'scheduled' | 'hot' | 'ready' | 'login' | 'loading' | 'starting' | 'unavailable' | 'dead' | 'auth_failed'
export type QuotaTone = 'ok' | 'warn' | 'danger'

export function cooldownLabel(until?: string | null) {
  if (!until) return ''
  const milliseconds = Date.parse(until) - Date.now()
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return ''
  const seconds = Math.ceil(milliseconds / 1000)
  return seconds < 60 ? `${seconds}s` : `${Math.ceil(seconds / 60)}m`
}

export function modelCooldownEntries(account: AccountRow) {
  return Object.entries(account.model_cooldowns ?? {})
    .filter(([, until]) => Boolean(cooldownLabel(until)))
    .map(([model, until]) => ({
      model,
      until,
      source: account.model_cooldown_sources?.[model] || 'upstream',
    }))
    .sort((left, right) => left.model.localeCompare(right.model))
}

export function accountCooldownParts(account: AccountRow) {
  const upstream = cooldownLabel(account.upstream_down_until)
  const gateway = cooldownLabel(account.gateway_down_until)
  // Pick the latest still-active deadline across the merged and split fields:
  // an SSE event or refresh can update one field while another stays stale.
  let latestAt = 0
  let latestValue = ''
  for (const value of [account.down_until, account.cooldown_until, account.upstream_down_until, account.gateway_down_until]) {
    if (!value) continue
    const at = Date.parse(value)
    if (!Number.isFinite(at) || at <= Date.now()) continue
    if (at > latestAt) {
      latestAt = at
      latestValue = value
    }
  }
  const any = latestValue ? cooldownLabel(latestValue) : ''
  return { upstream, gateway, any }
}

export type AccountErrorPresentation = {
  scope: 'account' | 'model'
  models: string[]
}

// accountErrorPresentation hides retired last_error text unless a matching
// live cooldown proves the failure is still relevant. Model-scoped failures
// remain visible while their model clock runs, but never style the whole
// account as unhealthy.
export function accountErrorPresentation(account: AccountRow): AccountErrorPresentation | null {
  if (!(account.last_error || account.lastError)) return null
  const state = accountState(account)
  const accountWide = Boolean(accountCooldownParts(account).any) || state === 'cooling' || state === 'quota_exhausted' || state === 'dead' || state === 'auth_failed' || state === 'login' || state === 'unavailable'
  if (accountWide) return { scope: 'account', models: [] }
  const models = modelCooldownEntries(account).map((entry) => entry.model)
  return models.length ? { scope: 'model', models } : null
}

export function accountState(account: AccountRow): AccountState {
  if (!account.enabled) return 'disabled'
  if (account.status === 'quota_exhausted' || account.quota?.exceeded) return 'quota_exhausted'
  const cooling = accountCooldownParts(account)
  if (account.status === 'cooling' || cooling.any || cooling.upstream || cooling.gateway) return 'cooling'
  // Outside the daily / weekday window: still enabled, not routable for chat.
  if (accountScheduleClosed(account)) return 'scheduled'
  if (account.status === 'dead' || account.runtime_state === 'dead') return 'dead'
  if (account.status === 'auth_failed' || account.runtime_state === 'auth_failed') return 'auth_failed'
  if (account.status === 'login_required') return 'login'
  if ((account.status === 'starting' || account.runtime_state === 'starting') && !account.hot && !account.ready) {
    return account.quota ? 'starting' : 'loading'
  }
  if (account.status === 'ready') return account.hot ? 'hot' : 'ready'
  if (account.hot) return 'hot'
  if (account.ready) return 'ready'
  if (account.status === 'error' || account.status === 'offline') return 'unavailable'
  return 'unavailable'
}

export function isAvailable(account: AccountRow) {
  const state = accountState(account)
  return state === 'hot' || state === 'ready'
}

/**
 * Apply one SSE `account` event to an account row. Account events are full
 * cooldown projections from the pool item, so an absent cooldown means the
 * clocks were cleared. The persisted `status` column can still say "cooling"
 * until the next API read reconciles it (the backend reconciles on read), so
 * clear that stale status here to keep the card honest without a refresh.
 */
export function applyAccountStateEvent(account: AccountRow, data: AccountStateEvent): AccountRow {
  const next = { ...account }
  if (data.runtime_state) next.runtime_state = data.runtime_state
  if (typeof data.ready === 'boolean') next.ready = data.ready
  next.cooldown_until = data.cooldown_until || null
  next.down_until = data.cooldown_until || undefined
  if (data.upstream_down_until !== undefined) next.upstream_down_until = data.upstream_down_until || undefined
  if (data.gateway_down_until !== undefined) next.gateway_down_until = data.gateway_down_until || undefined
  if (data.model_cooldowns !== undefined) next.model_cooldowns = data.model_cooldowns || undefined
  if (data.model_cooldown_sources !== undefined) next.model_cooldown_sources = data.model_cooldown_sources || undefined
  if (data.last_error !== undefined) next.last_error = data.last_error
  if (data.last_kind !== undefined) next.last_error_kind = data.last_kind || undefined
  const cooldownActive = Boolean(accountCooldownParts(next).any)
  if (!cooldownActive && account.status === 'cooling') {
    const runtimeState = String(next.runtime_state || '').toLowerCase()
    if (runtimeState === 'dead' || runtimeState === 'auth_failed' || runtimeState === 'starting' || runtimeState === 'login_required') {
      next.status = runtimeState
    } else {
      next.status = 'ready'
      next.last_error = ''
      next.last_error_kind = undefined
    }
  }
  return next
}

// checkedInToday mirrors the backend's CheckedInLocalDay: a check-in only
// counts for today when it succeeded (or was already done) and landed on the
// account's local calendar day. The timezone is the provider check-in policy
// zone (undefined falls back to the browser zone). Used by the account card
// badge and the batch "check in all" skip logic.
export function checkedInToday(account: AccountRow, timezone?: string) {
  const status = account.last_checkin_status
  if ((status !== 'success' && status !== 'already') || !account.last_checkin_at) return false
  const recorded = new Date(account.last_checkin_at)
  if (Number.isNaN(recorded.getTime())) return false
  const dayOf = (value: Date) => new Intl.DateTimeFormat('en-CA', {
    timeZone: timezone || undefined,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(value)
  return dayOf(recorded) === dayOf(new Date())
}

export function runtimeSegments(state: AccountState) {
  if (state === 'hot') return 12
  if (state === 'ready') return 9
  if (state === 'cooling') return 5
  if (state === 'scheduled') return 4
  if (state === 'login') return 3
  if (state === 'loading') return 6
  if (state === 'starting') return 6
  if (state === 'unavailable') return 2
  if (state === 'auth_failed') return 3
  if (state === 'dead') return 2
  return 1
}

export function runtimeTone(state: AccountState): 'ok' | 'warn' | 'danger' | 'muted' {
  if (state === 'hot' || state === 'ready') return 'ok'
  if (state === 'cooling' || state === 'quota_exhausted' || state === 'scheduled') return 'warn'
  if (state === 'loading' || state === 'starting') return 'warn'
  if (state === 'auth_failed' || state === 'unavailable' || state === 'dead') return 'danger'
  if (state === 'login') return 'danger'
  return 'muted'
}

export function formatQuotaAmount(value: number | undefined) {
  if (value == null || !Number.isFinite(value)) return '—'
  if (Math.abs(value) >= 1000) return `${(value / 1000).toFixed(value % 1000 === 0 ? 0 : 1)}k`
  return String(Math.round(value * 100) / 100)
}

export function formatQuotaAmountExact(value: number | undefined) {
  if (value == null || !Number.isFinite(value)) return '—'
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 })
}

export function quotaUsedRatio(quota: AccountQuota) {
  const percentage = quota.percentage ?? 0
  if (!Number.isFinite(percentage)) return 0
  return Math.min(1, Math.max(0, percentage / 100))
}

export function quotaTone(quota: Pick<AccountQuota, 'percentage' | 'exceeded'>): QuotaTone {
  const percentage = quota.percentage ?? 0
  if (quota.exceeded) return 'danger'
  if (percentage >= 80) return 'warn'
  return 'ok'
}

export function quotaWindows(quota: AccountQuota) {
  return (quota.windows ?? []).filter((window) => Boolean(window.id))
}

const codexPlanLabels: Record<string, string> = {
  free: 'Free',
  go: 'Go',
  plus: 'Plus',
  pro: 'Pro',
  pro_plus: 'Pro+',
  proplus: 'Pro+',
  prolite: 'Pro Lite',
  promax: 'Pro Max',
  team: 'Team',
  business: 'Business',
  enterprise: 'Enterprise',
  power: 'Power',
  edu: 'Edu',
  edu_plus: 'Edu Plus',
  edu_pro: 'Edu Pro',
  education: 'Education',
}

// codexPlanLabel turns an upstream plan_type into the subscription name shown
// on the account card. Unknown values stay readable; empty stays hidden.
export function codexPlanLabel(plan: string | undefined) {
  const raw = plan?.trim().toLowerCase() ?? ''
  if (!raw || raw === 'unknown' || raw === 'guest') return ''
  return codexPlanLabels[raw] ?? raw
    .replace(/[_-]+/g, ' ')
    .replace(/\bplus\b/gi, '+')
    .replace(/\s+\+/g, '+')
    .replace(/\b\w/g, (char) => char.toUpperCase())
}

export function quotaWindowLabel(window: AccountQuotaWindow, t: (key: string) => string) {
  if (window.id === 'daily') return t('quotaDaily')
  if (window.id === 'weekly') return t('quotaWeekly')
  if (window.id === 'monthly') return t('quotaMonthly')
  if (window.id === 'fiveHour') return t('quotaFiveHour')
  if (window.id === 'weeklyLimit') return t('quotaWeeklyLimit')
  if (window.id === 'monthlyLimit') return t('quotaMonthlyLimit')
	  if (window.id === 'overage') return t('quotaOverageWindow')
	  if (window.id === 'longterm') return t('quotaLongterm')
	  return window.label || t('quota')
}

// quotaHasMeter is false for a snapshot that only carries an overage switch
// and no usage reading. The card then keeps the loading placeholder instead
// of drawing a 0/0 meter.
export function quotaHasMeter(quota: AccountQuota | undefined) {
  if (!quota) return false
  if ((quota.windows ?? []).some((window) => window.id)) return true
  if ((quota.total ?? 0) > 0 || (quota.used ?? 0) > 0 || (quota.remaining ?? 0) > 0 || (quota.percentage ?? 0) > 0) return true
  if (quota.unit === 'balance') return Number.isFinite(quota.remaining ?? NaN)
  return Boolean(quota.has_add_on || quota.has_resource_package)
}

export function quotaResetLabel(resetAt: string | undefined, t: (key: string, vars?: Record<string, string | number>) => string) {
  if (!resetAt) return ''
  const milliseconds = Date.parse(resetAt) - Date.now()
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return t('quotaResetsSoon')
  const minutes = Math.max(1, Math.ceil(milliseconds / 60000))
  if (minutes < 60) return t('quotaResetsInMinutes', { n: minutes })
  return t('quotaResetsInHours', { n: Math.round(minutes / 60) })
}

// quotaExpiryLabel renders the soonest package expiry, e.g.
// "1,500 credits expire on 10/1". returns '' when the provider did not report
// an expiry.
export function quotaExpiryLabel(
  quota: { expires_at?: number; expiring_remain?: number; unit?: string },
  t: (key: string, vars?: Record<string, string | number>) => string,
) {
  if (!quota.expires_at || quota.expires_at <= 0 || !Number.isFinite(quota.expires_at)) return ''
  const date = new Date(quota.expires_at * 1000)
  if (Number.isNaN(date.getTime())) return ''
  const day = `${date.getFullYear()}/${date.getMonth() + 1}/${date.getDate()}`
  const amount = quota.expiring_remain && quota.expiring_remain > 0
    ? `${formatQuotaAmount(quota.expiring_remain)} `
    : ''
  return t('quotaExpiresOn', { amount, unit: quota.unit || 'credits', date: day })
}
