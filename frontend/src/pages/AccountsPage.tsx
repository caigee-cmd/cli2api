import { toast } from '@/lib/toast'
import { copyText } from '@/lib/clipboard'
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ChangeEvent } from 'react'
import { Button, Label, ListBox, Select } from '@heroui/react'
import { ArrowsClockwise } from '@phosphor-icons/react/dist/csr/ArrowsClockwise'
import { CalendarCheck } from '@phosphor-icons/react/dist/csr/CalendarCheck'
import { DownloadSimple } from '@phosphor-icons/react/dist/csr/DownloadSimple'
import { MagnifyingGlass } from '@phosphor-icons/react/dist/csr/MagnifyingGlass'
import { Plus } from '@phosphor-icons/react/dist/csr/Plus'
import { UploadSimple } from '@phosphor-icons/react/dist/csr/UploadSimple'
import { type AccountBusyKind, type CheckinFeedback } from '@/components/account/AccountCard'
import { AccountCardRow, type CardAction } from '@/components/account/AccountCardRow'
import { BrandMark } from '@/components/BrandMark'
import { EmptyPanel } from '@/components/ui/EmptyPanel'
import { CaiaiSoftLink } from '@/components/CaiaiSoftLink'
import { PageAlert } from '@/components/ui/PageAlert'
import { FilterToggle } from '@/components/ui/FilterToggle'
import { ListPager } from '@/components/ui/ListPager'
import { ACCOUNT_PAGE_SIZES, type PageSize } from '@/components/ui/listPagerConfig'
import { SearchBar } from '@/components/ui/SearchBar'
import { useAccountEvents } from '@/hooks/useAccountEvents'
import { useI18n } from '@/hooks/useI18n'
import type { AccountStateEvent, CheckinStateEvent, CheckinStatusStateEvent, QuotaStateEvent, ServerEvent } from '@/api/events'
import type { ModelCoverageAccount } from '@/api/types'
import {
  checkinAccount,
  checkinAll,
  clearAccountCooldown,
  claimStudentCredit,
  deleteAccount,
  exportAccount,
  exportAccountBundle,
  importAccountBundle,
  fetchAccounts,
  fetchModelCoverage,
  fetchProvidersCached,
  completeLoginCallback,
  fetchLoginStatus,
  importAccount,
  loginWithPat,
  pullAccountOverage,
  refreshAccount,
  refreshDisplayCatalog,
  setAccountOverage,
  startDeviceLogin,
  updateAccount,
  type ProviderDescriptor,
} from '@/api/overview'
import { fetchSystemSettings, type SystemSettings } from '@/api/system'
import { AccountsPageSkeleton } from '@/components/ui/PageSkeletons'
import {
  accountState,
  applyAccountStateEvent,
  formatQuotaAmount,
  type AccountRow,
} from '@/lib/account'
import {
  createAccountSync,
  mergeAccountSnapshot,
  mergeSingleAccount,
} from '@/lib/accountSync'
import { accountProviderFamilyLabel } from '@/lib/provider'
import { ProviderMark } from '@/components/ProviderMark'
import {
  detectImportBundle,
  kiroRegionOf,
  looksLikeKiro,
  parseImportBundleText,
  type ImportDetectResult,
  type ImportRegion,
} from '@/lib/accountImportDetect'
import {
  importWorkbuddyBundle,
  summarizeWorkbuddyImportResult,
  type WorkbuddyImportResult,
} from '@/lib/workbuddyImport'
import { downloadAccountBundle, parseAccountBundleText } from '@/lib/accountBundle'
import type { AccountBundle } from '@/api/overview'

const AccountCheckinRecordsModal = lazy(() => import('@/components/account/AccountCheckinRecordsModal').then((module) => ({ default: module.AccountCheckinRecordsModal })))
const AccountModelsModal = lazy(() => import('@/components/account/AccountModelsModal').then((module) => ({ default: module.AccountModelsModal })))
const EditAccountModal = lazy(() => import('@/components/account/EditAccountModal').then((module) => ({ default: module.EditAccountModal })))
const AddAccountModal = lazy(() => import('@/components/AddAccountModal').then((module) => ({ default: module.AddAccountModal })))
const BatchImportConfirmModal = lazy(() => import('@/components/account/BatchImportConfirmModal').then((module) => ({ default: module.BatchImportConfirmModal })))
const AccountBundleImportModal = lazy(() => import('@/components/account/AccountBundleImportModal').then((module) => ({ default: module.AccountBundleImportModal })))
const ConfirmDialog = lazy(() => import('@/components/ui/ConfirmDialog').then((module) => ({ default: module.ConfirmDialog })))

function kiroImportEntries(bundle: Record<string, unknown>): Record<string, unknown>[] {
  if (!Array.isArray(bundle.accounts)) return [bundle]
  const entries = bundle.accounts.filter((entry): entry is Record<string, unknown> => (
    Boolean(entry) && typeof entry === 'object' && !Array.isArray(entry) && looksLikeKiro(entry as Record<string, unknown>)
  ))
  return entries.length > 0 ? entries : [bundle]
}

function normalizeKiroImportBundle(bundle: Record<string, unknown>, region: ImportRegion) {
  const entries = kiroImportEntries(bundle)
  const named = entries.find((entry) => typeof entry.nickname === 'string' || typeof entry.email === 'string')
  const nickname = typeof named?.nickname === 'string' ? named.nickname.trim() : ''
  const email = typeof named?.email === 'string' ? named.email.trim() : ''
  return {
    format: 'kiro-oauth-v1',
    provider: 'kiro',
    region: kiroRegionOf(entries[0] || bundle) || region,
    enabled: true,
    name: entries.length === 1 ? (nickname || email || undefined) : undefined,
    accounts: entries.map((entry) => ({
      ...entry,
      region: kiroRegionOf(entry) || region,
    })),
  }
}

type AccountFilter = 'all' | 'available' | 'attention' | 'disabled'
const ALL_PROVIDERS = '__all__'

const EMPTY_ACCOUNTS: AccountRow[] = []
const ACCOUNT_REFRESH_BATCH_SIZE = 2

export function AccountsPage() {
  const { t } = useI18n()
  const [providers, setProviders] = useState<ProviderDescriptor[]>([])
  const [settings, setSettings] = useState<SystemSettings | null>(null)
  const [checkinError, setCheckinError] = useState('')
  const [accounts, setAccounts] = useState<AccountRow[]>([])
  const [accountsLoading, setAccountsLoading] = useState(true)
  const [coverageByAccount, setCoverageByAccount] = useState<Record<string, ModelCoverageAccount>>({})
  const rows = accounts
  const hasAccounts = rows.length > 0
  const [addOpen, setAddOpen] = useState(false)
  const [batchImporting, setBatchImporting] = useState(false)
  const [bundleExporting, setBundleExporting] = useState(false)
  const [bundleImporting, setBundleImporting] = useState(false)
  const [bundleConfirmOpen, setBundleConfirmOpen] = useState(false)
  const [bundleImportData, setBundleImportData] = useState<AccountBundle | null>(null)
  const [bundleImportFileName, setBundleImportFileName] = useState('')
  const [batchConfirmOpen, setBatchConfirmOpen] = useState(false)
  const [batchDetection, setBatchDetection] = useState<ImportDetectResult | null>(null)
  const [batchBundle, setBatchBundle] = useState<Record<string, unknown> | null>(null)
  const [batchFileName, setBatchFileName] = useState('')
  const [busyById, setBusyById] = useState<Partial<Record<string, AccountBusyKind>>>({})
  const setAccountBusy = useCallback((id: string, kind: AccountBusyKind) => {
    setBusyById((current) => ({ ...current, [id]: kind }))
  }, [])
  const clearAccountBusy = useCallback((id: string, kind: AccountBusyKind) => {
    setBusyById((current) => {
      if (current[id] !== kind) return current
      const next = { ...current }
      delete next[id]
      return next
    })
  }, [])
  const [patById, setPatById] = useState<Record<string, string>>({})
  const [callbackById, setCallbackById] = useState<Record<string, string>>({})
  const [noteById, setNoteById] = useState<Record<string, string>>({})
  const [checkinFeedbackById, setCheckinFeedbackById] = useState<Record<string, CheckinFeedback>>({})
  const [urlById, setUrlById] = useState<Record<string, string>>({})
  const [confirmId, setConfirmId] = useState<string | null>(null)
  const [modelsId, setModelsId] = useState<string | null>(null)
  const [checkinHistoryId, setCheckinHistoryId] = useState<string | null>(null)
  const [editId, setEditId] = useState<string | null>(null)
  const [authPanelId, setAuthPanelId] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<AccountFilter>('all')
  const [providerFilter, setProviderFilter] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState<PageSize>(20)
  const [enabledById, setEnabledById] = useState<Record<string, boolean>>({})
  const [nameById, setNameById] = useState<Record<string, string>>({})
  const [inflightById, setInflightById] = useState<Record<string, number>>({})
  const [priorityById, setPriorityById] = useState<Record<string, number>>({})
  const [quotaRefreshing, setQuotaRefreshing] = useState(false)
  const [checkinAllRunning, setCheckinAllRunning] = useState(false)
  const aliveRef = useRef(true)
  const reloadSeq = useRef(0)
  /**
   * Single ordering authority for the three writers of an account row (list
   * reload, single-account refresh, SSE event). Decisions use the server event
   * sequence only, never the browser clock, so a skewed client or a slow
   * response cannot resurrect older state.
   */
  const [accountSync] = useState(() => createAccountSync())
  const reloadAccounts = useCallback(async (refresh = false) => {
    const seq = ++reloadSeq.current
    // Stamp the read with the newest event seq already seen: the server cannot
    // answer with state older than those events.
    const issuedSeq = accountSync.issueSeq()
    try {
      const [response, coverage] = await Promise.all([
        fetchAccounts(refresh),
        // Coverage is advisory. A failure here must not hide the account list.
        fetchModelCoverage().catch(() => null),
      ])
      const next = response.data || EMPTY_ACCOUNTS
      // Mount, add, toggle, check-in, cooldown clear, settings save, import and
      // the SSE handler all reload concurrently; without this guard a slow
      // early response overwrites a newer toggle/rename/quota state.
      if (seq !== reloadSeq.current) return next
      // Per-account ordering: a row that already received a newer event keeps
      // its current object instead of being reverted by this snapshot.
      setAccounts((current) => mergeAccountSnapshot(current, next, accountSync, issuedSeq).rows)
      const byAccount: Record<string, ModelCoverageAccount> = {}
      for (const entry of coverage?.accounts || []) {
        if (entry.account_id) byAccount[entry.account_id] = entry
      }
      setCoverageByAccount(byAccount)
      return next
    } finally {
      if (seq === reloadSeq.current) setAccountsLoading(false)
    }
  }, [accountSync])

  const refreshAccountsInBatches = useCallback(async (ids: string[], forceQuota = true) => {
    const accountIds = [...new Set(ids)]
    if (!accountIds.length) return { total: 0, failed: 0, errors: [] as string[] }
    const total = accountIds.length
    // Aggregate failures per account instead of mutating a shared object inside
    // the concurrent Promise.all workers: those interleaved `failed += 1`
    // updates race each other and lose counts, so a batch where several
    // accounts failed could under-report how many really did.
    const failures = new Map<string, string>()
    for (let start = 0; start < accountIds.length; start += ACCOUNT_REFRESH_BATCH_SIZE) {
      const batch = accountIds.slice(start, start + ACCOUNT_REFRESH_BATCH_SIZE)
      await Promise.all(batch.map(async (id) => {
        const issuedSeq = accountSync.issueSeq()
        try {
          const refreshed = await refreshAccount(id, { quota: forceQuota })
          setAccounts((current) => mergeSingleAccount(current, refreshed, accountSync, issuedSeq).rows)
        } catch (error) {
          // Surface the failure to the caller instead of swallowing it: a
          // batch where every account failed must not report success.
          const message = error instanceof Error ? error.message : String(error)
          failures.set(id, message)
          setNoteById((current) => ({ ...current, [id]: message }))
        }
      }))
    }
    return { total, failed: failures.size, errors: [...failures.values()] }
  }, [accountSync])

  const onAccountEvent = useCallback((event: ServerEvent) => {
    // Every frame advances the server high-water mark, including the types
    // this page does not render, so a later read is stamped correctly.
    const seq = Number(event.seq)
    if (!accountSync.noteEvent(seq)) return
    /** Applies `patch` only when this event is newer than the row's state. */
    const apply = (id: string | undefined, patch: (account: AccountRow) => AccountRow) => {
      if (!id) return
      if (!accountSync.acceptEvent(id, seq)) return
      setAccounts((current) => current.map((account) => account.id === id ? patch(account) : account))
    }
    if (event.type === 'account') {
      const data = (event.data || {}) as AccountStateEvent
      apply(data.account_id || event.account_id, (account) => applyAccountStateEvent(account, data))
      return
    }
    if (event.type === 'quota') {
      const data = (event.data || {}) as QuotaStateEvent
      if (!data.quota) return
      apply(data.account_id || event.account_id, (account) => ({ ...account, quota: data.quota }))
      return
    }
    if (event.type === 'checkin_status') {
      const data = (event.data || {}) as CheckinStatusStateEvent
      // Status sync is a read. It must not move the claim time or open the
      // transient check-in banner.
      apply(data.account_id || event.account_id, (account) => ({
        ...account,
        last_checkin_status: data.status || account.last_checkin_status,
        last_checkin_msg: data.message || account.last_checkin_msg,
        last_checkin_synced_at: data.synced_at || account.last_checkin_synced_at,
      }))
      return
    }
    if (event.type === 'checkin') {
      const data = (event.data || {}) as CheckinStateEvent
      const id = data.account_id || event.account_id
      if (!id) return
      if (!accountSync.acceptEvent(id, seq)) return
      const status = String(data.status || '').toLowerCase()
      const kind: CheckinFeedback['kind'] = status === 'already' || status === 'skipped'
        ? status
        : status === 'error' || status === 'unknown'
          ? 'error'
          : 'success'
      const reward = typeof data.reward_credits === 'number' && data.reward_credits > 0
        ? t('checkinRewardSuffix', { credits: formatQuotaAmount(data.reward_credits) })
        : ''
      const message = `${data.message || ''}${reward}`.trim()
      setAccounts((current) => current.map((account) => account.id === id
        ? {
            ...account,
            last_checkin_status: data.status || account.last_checkin_status,
            last_checkin_msg: data.message || account.last_checkin_msg,
            last_checkin_at: data.at || account.last_checkin_at,
          }
        : account))
      setCheckinFeedbackById((current) => ({ ...current, [id]: { kind, message: message || undefined } }))
    }
  }, [accountSync, t])
  useAccountEvents(onAccountEvent)

  useEffect(() => {
    let active = true
    void Promise.all([fetchProvidersCached(), fetchSystemSettings()]).then(([providerData, systemData]) => {
      if (!active) return
      setProviders(providerData.data || [])
      setSettings(systemData)
    }).catch((error) => {
      if (active) setCheckinError(error instanceof Error ? error.message : String(error))
    })
    return () => { active = false }
  }, [])
  // One initial load per mount (list + coverage). Quota refresh only covers
  // accounts that have never reported one. Keep this pass best-effort: an
  // upstream quota endpoint can legitimately return an empty response, and a
  // forced quota call would make a background page load surface a 502 even
  // though the account list is fine. Manual per-card updates still force quota.
  useEffect(() => {
    let active = true
    aliveRef.current = true
    void reloadAccounts(false)
      .then((next) => {
        if (!active) return
        const missingQuota = (next || []).filter((account) => !account.quota).map((account) => account.id)
        if (missingQuota.length === 0) return
        return refreshAccountsInBatches(missingQuota, false)
      })
      .catch((error) => {
        if (active) setCheckinError(error instanceof Error ? error.message : String(error))
      })
    return () => {
      active = false
      aliveRef.current = false
    }
  }, [reloadAccounts, refreshAccountsInBatches])

  // Stable card-action dispatch. AccountCardRow receives this one callback
  // (identity never changes across renders), which forwards to the latest
  // render's handlers through a ref. This is what lets React.memo skip
  // re-rendering every account card when only one card's state changed.
  const cardActionRef = useRef<(action: CardAction) => void>(() => undefined)
  const onCardAction = useCallback((action: CardAction) => cardActionRef.current(action), [])
  useEffect(() => {
    cardActionRef.current = (action: CardAction) => {
      switch (action.kind) {
        case 'patChange':
          setPatById((current) => ({ ...current, [action.id]: action.value }))
          return
        case 'callbackChange':
          setCallbackById((current) => ({ ...current, [action.id]: action.value }))
          return
        case 'submitCallback':
          // oxlint-disable-next-line react/immutability
          void onCallback(action.id)
          return
        case 'deviceLogin':
          // oxlint-disable-next-line react/immutability
          void onDeviceLogin(action.id, action.loginMethod)
          return
        case 'patLogin':
          // oxlint-disable-next-line react/immutability
          void onPat(action.id)
          return
        case 'export':
          // oxlint-disable-next-line react/immutability
          void onExport(action.id)
          return
        case 'refresh':
          // oxlint-disable-next-line react/immutability
          void onRefreshAccount(action.id)
          return
        case 'delete':
          setConfirmId(action.id)
          return
        case 'toggle':
          // oxlint-disable-next-line react/immutability
          void onToggle(action.id, action.selected)
          return
        case 'toggleAutoCheckin':
          // oxlint-disable-next-line react/immutability
          void onToggleAutoCheckin(action.id, action.selected)
          return
        case 'checkin':
          // oxlint-disable-next-line react/immutability
          void onCheckin(action.id)
          return
        case 'claimStudentCredit':
          // oxlint-disable-next-line react/immutability
          void onClaimStudentCredit(action.id)
          return
        case 'viewCheckins':
          setCheckinHistoryId(action.id)
          return
        case 'edit':
          setEditId(action.id)
          return
        case 'toggleAuthPanel':
          setAuthPanelId((current) => (current === action.id ? null : action.id))
          return
        case 'viewModels':
          setModelsId(action.id)
          return
        case 'clearCooldown':
          // oxlint-disable-next-line react/immutability
          void onClearCooldown(action.id, action.model)
          return
        case 'pullOverage':
          // oxlint-disable-next-line react/immutability
          void onPullOverage(action.id)
          return
        case 'toggleOverage':
          // oxlint-disable-next-line react/immutability
          void onToggleOverage(action.id, action.enabled)
          return
      }
    }
  })

  function checkinPolicyFor(account: AccountRow) {
    return providers.find((provider) => provider.id === account.provider)?.regions.find((region) => region.id === account.region)?.checkin
  }

  function browserLoginFor(account: AccountRow) {
    const descriptor = providers.find((provider) => provider.id === account.provider)
    return descriptor ? descriptor.capabilities?.browser_login !== false : true
  }

  function patLoginFor(account: AccountRow) {
    const descriptor = providers.find((provider) => provider.id === account.provider)
    return descriptor ? descriptor.capabilities?.pat_login !== false : true
  }

  function checkinTimezoneFor(account: AccountRow) {
    const timezone = checkinPolicyFor(account)?.timezone
    // Check-in policies always run on the provider's server calendar. Never
    // fall back to the browser/PC zone, even if an old backend still says Local.
    const resolved = timezone === 'Local' ? 'Asia/Shanghai' : timezone || 'Asia/Shanghai'
    // Settings report the zone as "MST -07:00", which Intl rejects.
    try {
      Intl.DateTimeFormat('en-CA', { timeZone: resolved })
      return resolved
    } catch {
      return undefined
    }
  }
  const displayRows = useMemo(() => rows.map((account) => {
    const enabled = enabledById[account.id]
    const name = nameById[account.id]
    const inflight = inflightById[account.id]
    const priority = priorityById[account.id]
    // Preserve object identity when no optimistic override exists for this
    // account. Rebuilding every object on each render breaks React.memo on the
    // account card rows and re-renders all cards whenever any override map is
    // non-empty (e.g. during a single card's toggle in flight).
    if (enabled === undefined && name === undefined && inflight === undefined && priority === undefined) {
      return account
    }
    let next = account
    if (enabled !== undefined) next = { ...next, enabled }
    if (name !== undefined) next = { ...next, name }
    if (inflight !== undefined) next = { ...next, max_inflight: inflight }
    if (priority !== undefined) next = { ...next, priority }
    return next
  }), [enabledById, inflightById, nameById, priorityById, rows])

  const statusCounts = useMemo(() => {
    const counts = { all: displayRows.length, available: 0, attention: 0, disabled: 0 }
    for (const account of displayRows) {
      const state = accountState(account)
      if (state === 'hot' || state === 'ready') counts.available += 1
      else if (state === 'disabled') counts.disabled += 1
      // Outside the availability window is intentional scheduling, not a fault.
      if (account.enabled && state !== 'hot' && state !== 'ready' && state !== 'scheduled') counts.attention += 1
    }
    return counts
  }, [displayRows])
  const providerCounts = useMemo(() => {
    const counts = new Map<string, number>()
    for (const account of displayRows) {
      const key = String(account.provider || 'qoder').toLowerCase()
      counts.set(key, (counts.get(key) || 0) + 1)
    }
    return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  }, [displayRows])
  const confirmAccount = displayRows.find((account) => account.id === confirmId)
  const modelsAccount = displayRows.find((account) => account.id === modelsId) || null
  const checkinHistoryAccount = displayRows.find((account) => account.id === checkinHistoryId) || null
  const editAccount = displayRows.find((account) => account.id === editId) || null
  const filteredRows = useMemo(() => {
    const normalized = query.trim().toLowerCase()
    return displayRows.filter((account) => {
      const state = accountState(account)
      const matchesFilter = filter === 'all'
        || (filter === 'available' && (state === 'hot' || state === 'ready'))
        || (filter === 'attention' && account.enabled && state !== 'hot' && state !== 'ready' && state !== 'scheduled')
        || (filter === 'disabled' && state === 'disabled')
      if (!matchesFilter) return false
      if (providerFilter && String(account.provider || 'qoder').toLowerCase() !== providerFilter) return false
      if (!normalized) return true
      return [account.name, account.id, account.remote_uid, account.provider, account.auth_type]
        .some((value) => String(value || '').toLowerCase().includes(normalized))
    })
  }, [displayRows, filter, providerFilter, query])
  const filterKey = [query, filter, providerFilter, pageSize].join('\0')
  const [appliedFilterKey, setAppliedFilterKey] = useState(filterKey)
  if (appliedFilterKey !== filterKey) {
    setAppliedFilterKey(filterKey)
    setPage(1)
  }
  const pageCount = Math.max(1, Math.ceil(filteredRows.length / pageSize))
  const currentPage = Math.min(appliedFilterKey !== filterKey ? 1 : Math.max(1, page), pageCount)
  if (page !== currentPage) {
    setPage(currentPage)
  }
  const pagedRows = useMemo(() => {
    const start = (currentPage - 1) * pageSize
    return filteredRows.slice(start, start + pageSize)
  }, [currentPage, filteredRows, pageSize])

  if (accountsLoading && !hasAccounts) return <AccountsPageSkeleton />

  async function run(id: string, kind: AccountBusyKind, action: () => Promise<void>) {
    setAccountBusy(id, kind)
    setNoteById((current) => ({ ...current, [id]: '' }))
    try {
      await action()
      return true
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      setNoteById((current) => ({ ...current, [id]: message }))
      // Card action errors used to live only in the auth-panel note, which is
      // hidden while the panel is closed. Surface them as a toast as well.
      toast({ type: 'error', title: t('toastFailed'), description: message })
      return false
    } finally {
      clearAccountBusy(id, kind)
    }
  }

  async function onDeviceLogin(id: string, loginMethod?: string) {
    setAuthPanelId(id)
    await run(id, 'device', async () => {
      setNoteById((current) => ({ ...current, [id]: t('wizardStartingSession') }))
      const output = await startDeviceLogin(id, loginMethod)
      if (output.authUrl) {
        setUrlById((current) => ({ ...current, [id]: output.authUrl || '' }))
      }
      let loginStatus = String(output.status || '')
      for (let attempt = 0; attempt < 60; attempt++) {
        await new Promise((resolve) => window.setTimeout(resolve, 2000))
        if (!aliveRef.current) return
        const status = await fetchLoginStatus(id)
        if (!aliveRef.current) return
        const login = status.login || {}
        loginStatus = String(login.status || '')
        setNoteById((current) => ({ ...current, [id]: login.message || t('waitingQoderLogin') }))
        if (loginStatus === 'ok' || loginStatus === 'error') break
      }
      if (loginStatus === 'ok') {
        setAuthPanelId((current) => (current === id ? null : current))
        setNoteById((current) => ({ ...current, [id]: '' }))
        toast({ type: 'success', title: t('wizardAccountReady') })
      } else if (loginStatus !== 'error') {
        setNoteById((current) => ({ ...current, [id]: t('wizardLoginTimeout') }))
      }
      await reloadAccounts(false)
      await refreshAccountsInBatches([id])
    })
  }

  async function onCallback(id: string) {
    const pasted = (callbackById[id] || '').trim()
    if (!pasted) {
      setNoteById((current) => ({ ...current, [id]: t('wizardCallbackPh') }))
      return
    }
    const ok = await run(id, 'callback', async () => {
      setNoteById((current) => ({ ...current, [id]: t('wizardStartingSession') }))
      await completeLoginCallback(id, pasted)
      setCallbackById((current) => ({ ...current, [id]: '' }))
      await reloadAccounts(false)
      await refreshAccountsInBatches([id])
    })
    if (ok) {
      setAuthPanelId((current) => (current === id ? null : current))
      setNoteById((current) => ({ ...current, [id]: '' }))
    }
  }

  async function onPat(id: string) {
    const pat = (patById[id] || '').trim()
    if (!pat) {
      setNoteById((current) => ({ ...current, [id]: t('pastePatFirst') }))
      return
    }
    await run(id, 'pat', async () => {
      setNoteById((current) => ({ ...current, [id]: t('wizardStartingSession') }))
      await loginWithPat(pat, id)
      setPatById((current) => ({ ...current, [id]: '' }))
      await reloadAccounts(false)
      await refreshAccountsInBatches([id])
    }).then((ok) => {
      if (!ok) return
      setAuthPanelId((current) => (current === id ? null : current))
      setNoteById((current) => ({ ...current, [id]: '' }))
      toast({ type: 'success', title: t('patDone') })
    })
  }

  async function onExport(id: string) {
    await run(id, 'export', async () => {
      const bundle = await exportAccount(id)
      const copiedOk = await copyText(JSON.stringify(bundle, null, 2))
      if (!copiedOk) throw new Error(t('keysCopyFailed'))
      setNoteById((current) => ({ ...current, [id]: t('credentialCopied') }))
      toast({ type: 'success', title: t('credentialCopied') })
    })
  }

  async function onExportAll() {
    if (bundleExporting) return
    setBundleExporting(true)
    const toastId = 'accounts-export-all'
    toast({ id: toastId, type: 'loading', title: t('toastAccountsExporting') })
    try {
      const bundle = await exportAccountBundle()
      downloadAccountBundle(bundle)
      toast({
        id: toastId,
        type: 'success',
        title: t('toastAccountsExported', { n: bundle.count ?? bundle.accounts.length }),
        description: t('bundleExportHint'),
      })
    } catch (error) {
      toast({
        id: toastId,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      setBundleExporting(false)
    }
  }

  function closeBundleConfirm() {
    if (bundleImporting) return
    setBundleConfirmOpen(false)
    setBundleImportData(null)
    setBundleImportFileName('')
  }

  async function onBundleImportFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    try {
      const raw = await file.text()
      const bundle = parseAccountBundleText(raw)
      setBundleImportData(bundle)
      setBundleImportFileName(file.name)
      setBundleConfirmOpen(true)
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      toast({
        type: 'error',
        title: message === 'bad_json' ? t('wizardBadJson') : t('bundleImportUnrecognized'),
      })
    }
  }

  async function onBundleImportConfirm() {
    if (!bundleImportData || bundleImporting) return
    setBundleImporting(true)
    const toastId = 'bundle-import-accounts'
    toast({ id: toastId, type: 'loading', title: t('bundleImportLoading') })
    try {
      const result = await importAccountBundle(bundleImportData)
      const succeeded = result.succeeded ?? 0
      const failed = result.failed ?? 0
      const failureSummary = (result.errors || [])
        .slice(0, 3)
        .map((item) => item.message || `index ${item.index}`)
        .filter(Boolean)
        .join('; ')
      toast({
        id: toastId,
        type: failed > 0 && succeeded === 0 ? 'error' : failed > 0 ? 'info' : 'success',
        title: failed > 0
          ? t('accountImportPartial').replace('{ok}', String(succeeded)).replace('{fail}', String(failed))
          : t('accountImportBatch').replace('{n}', String(succeeded)),
        description: failureSummary || undefined,
      })
      setBundleConfirmOpen(false)
      setBundleImportData(null)
      setBundleImportFileName('')
      if (succeeded > 0) await reloadAccounts(false)
    } catch (error) {
      toast({
        id: toastId,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      setBundleImporting(false)
    }
  }

  async function onToggle(id: string, selected: boolean) {
    setEnabledById((current) => ({ ...current, [id]: selected }))
    await run(id, 'toggle', async () => {
      await updateAccount(id, { enabled: selected })
      await reloadAccounts(false)
    })
    setEnabledById((current) => {
      const next = { ...current }
      delete next[id]
      return next
    })
  }

  async function onPullOverage(id: string) {
    toast({ id: `overage-${id}`, type: 'loading', title: t('overagePull') })
    setAccountBusy(id, 'overage-pull')
    const issuedSeq = accountSync.issueSeq()
    try {
      const refreshed = await pullAccountOverage(id)
      setAccounts((current) => mergeSingleAccount(current, refreshed, accountSync, issuedSeq).rows)
      toast({ id: `overage-${id}`, type: 'success', title: t('toastOveragePulled') })
    } catch (error) {
      toast({
        id: `overage-${id}`,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      clearAccountBusy(id, 'overage-pull')
    }
  }

  async function onToggleOverage(id: string, enabled: boolean) {
    toast({ id: `overage-${id}`, type: 'loading', title: t('overageTitle') })
    setAccountBusy(id, 'overage-switch')
    const issuedSeq = accountSync.issueSeq()
    try {
      const refreshed = await setAccountOverage(id, enabled)
      setAccounts((current) => mergeSingleAccount(current, refreshed, accountSync, issuedSeq).rows)
      toast({ id: `overage-${id}`, type: 'success', title: t(enabled ? 'toastOverageOn' : 'toastOverageOff') })
    } catch (error) {
      toast({
        id: `overage-${id}`,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      clearAccountBusy(id, 'overage-switch')
    }
  }

  async function onRefreshAccount(id: string) {
    toast({ id: `refresh-${id}`, type: 'loading', title: t('toastUpdatingAccountStatus') })
    setAccountBusy(id, 'refresh')
    setNoteById((current) => {
      const next = { ...current }
      delete next[id]
      return next
    })
    try {
      const result = await refreshAccountsInBatches([id])
      if (result.failed > 0) {
        toast({
          id: `refresh-${id}`,
          type: 'error',
          title: t('toastFailed'),
          description: result.errors[0] || t('toastFailed'),
        })
        return
      }
      // Rebuild the shared upstream display catalog so gateway-allowed views
      // re-filter against the just-refreshed per-account snapshots.
      await refreshDisplayCatalog().catch(() => undefined)
      toast({ id: `refresh-${id}`, type: 'success', title: t('toastAccountStatusUpdated') })
    } catch (error) {
      toast({
        id: `refresh-${id}`,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      clearAccountBusy(id, 'refresh')
    }
  }

  async function onRefreshAccountStatus() {
    setQuotaRefreshing(true)
    toast({ id: 'refresh-account-status', type: 'loading', title: t('toastUpdatingAccountStatus') })
    try {
      const result = await refreshAccountsInBatches(accounts.map((account) => account.id))
      if (result.total > 0 && result.failed >= result.total) {
        toast({
          id: 'refresh-account-status',
          type: 'error',
          title: t('toastFailed'),
          description: result.errors[0] || t('toastFailed'),
        })
        return
      }
      // Rebuild the shared display catalog before the final toast so a
      // partial failure is reported once, after the catalog refresh finishes.
      await refreshDisplayCatalog().catch(() => undefined)
      if (result.failed > 0) {
        // Report a partial failure honestly: some accounts refreshed fine, so
        // name how many failed instead of implying the whole batch did.
        toast({
          id: 'refresh-account-status',
          type: 'info',
          title: t('toastAccountStatusPartiallyUpdated', { failed: result.failed, total: result.total }),
          description: result.errors[0] || undefined,
        })
      } else {
        toast({ id: 'refresh-account-status', type: 'success', title: t('toastAccountStatusUpdated') })
      }
    } catch (error) {
      toast({
        id: 'refresh-account-status',
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      setQuotaRefreshing(false)
    }
  }

  function closeBatchConfirm() {
    if (batchImporting) return
    setBatchConfirmOpen(false)
    setBatchDetection(null)
    setBatchBundle(null)
    setBatchFileName('')
  }

  async function onBatchImportFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    try {
      const raw = await file.text()
      const record = parseImportBundleText(raw)
      const detection = detectImportBundle(record)
      if (!detection.provider) {
        toast({ type: 'error', title: t('batchImportUnrecognized') })
        return
      }
      setBatchBundle(record)
      setBatchDetection(detection)
      setBatchFileName(file.name)
      setBatchConfirmOpen(true)
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      toast({
        type: 'error',
        title: message === 'bad_json' ? t('wizardBadJson') : t('batchImportUnrecognized'),
        description: message === 'bad_json' ? undefined : message,
      })
    }
  }

  async function onBatchImportConfirm(region: ImportRegion) {
    if (!batchBundle || !batchDetection?.batchImportSupported || batchImporting) return
    setBatchImporting(true)
    const toastId = 'batch-import-accounts'
    toast({ id: toastId, type: 'loading', title: t('batchImportLoading') })
    try {
      const result = batchDetection.provider === 'kiro'
        ? await importAccount(normalizeKiroImportBundle(batchBundle, region)) as WorkbuddyImportResult
        : await importWorkbuddyBundle(batchBundle, { region })
      const { succeeded, failed, message } = summarizeWorkbuddyImportResult(result, t)
      toast({
        id: toastId,
        type: failed > 0 && succeeded === 0 ? 'error' : failed > 0 ? 'info' : 'success',
        title: message,
      })
      setBatchConfirmOpen(false)
      setBatchDetection(null)
      setBatchBundle(null)
      setBatchFileName('')
      if (succeeded > 0) await reloadAccounts(false)
    } catch (error) {
      toast({
        id: toastId,
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      setBatchImporting(false)
    }
  }

  async function onToggleAutoCheckin(id: string, selected: boolean) {
    await run(id, 'toggle', async () => {
      await updateAccount(id, { auto_checkin: selected })
      await reloadAccounts(false)
    })
  }

  async function onCheckinAll() {
    setCheckinAllRunning(true)
    toast({
      id: 'checkin-all',
      type: 'loading',
      title: t('toastCheckingInAll', { done: 0, total: rows.length }),
    })
    try {
      const response = await checkinAll()
      const results = response.data || []
      if (results.length === 0) {
        toast({ id: 'checkin-all', type: 'info', title: t('checkinAllEmpty') })
        return
      }
      const summary = { checked: 0, skipped: 0, failed: 0 }
      const feedback: Record<string, { kind: 'already' | 'skipped' | 'error' | 'success'; message?: string }> = {}
      for (const result of results) {
        const raw = String(result.status || '').toLowerCase()
        const kind = raw === 'already' || raw === 'skipped' || raw === 'error' ? raw : 'success'
        if (kind === 'error') summary.failed += 1
        else if (kind === 'skipped' || kind === 'already') summary.skipped += 1
        else summary.checked += 1
        feedback[result.account_id] = {
          kind,
          message: kind === 'error' ? result.message || t('checkinRecordFailed') : result.message,
        }
      }
      setCheckinFeedbackById((current) => ({ ...current, ...feedback }))
      const values = { checked: summary.checked, skipped: summary.skipped, failed: summary.failed }
      toast({
        id: 'checkin-all',
        type: summary.failed ? 'error' : 'success',
        title: t(summary.failed ? 'toastCheckedInAllFailed' : 'toastCheckedInAll', values),
      })
    } catch (error) {
      toast({
        id: 'checkin-all',
        type: 'error',
        title: t('toastFailed'),
        description: error instanceof Error ? error.message : String(error),
      })
    } finally {
      setCheckinAllRunning(false)
      await reloadAccounts(false).catch(() => undefined)
    }
  }

  async function onCheckin(id: string) {
    await run(id, 'checkin', async () => {
      let result: { last_checkin_status?: string; last_checkin_msg?: string } | undefined
      try {
        result = await checkinAccount(id)
      } catch (error) {
        setCheckinFeedbackById((current) => ({
          ...current,
          [id]: { kind: 'error', message: error instanceof Error ? error.message : String(error) },
        }))
        await reloadAccounts(false).catch(() => undefined)
        await refreshAccountsInBatches([id]).catch(() => undefined)
        return
      }
      const status = result?.last_checkin_status
      const message = result?.last_checkin_msg
      const kind = status === 'already' ? 'already' : status === 'skipped' ? 'skipped' : status === 'error' ? 'error' : 'success'
      setCheckinFeedbackById((current) => ({
        ...current,
        [id]: { kind, message: kind === 'error' ? message || t('checkinRecordFailed') : message },
      }))
      await reloadAccounts(false).catch(() => undefined)
      // Pull the real upstream quota/credits once more so the card reflects
      // the check-in grant (do not rely on the check-in response alone).
      await refreshAccountsInBatches([id]).catch(() => undefined)
    })
  }

  async function onClearCooldown(id: string, model?: string) {
    await run(id, 'clear-cooldown', async () => {
      await clearAccountCooldown(id, model)
      toast({ type: 'success', title: t(model ? 'cooldownModelCleared' : 'cooldownCleared') })
      // The SSE account event carries no model_cooldowns, so reload the list.
      await reloadAccounts(false).catch(() => undefined)
    })
  }

  async function onClaimStudentCredit(id: string) {
    await run(id, 'student-credit', async () => {
      const result = await claimStudentCredit(id)
      const titleKey = result.status === 'success'
        ? 'studentCreditClaimed'
        : result.status === 'already'
          ? 'studentCreditAlready'
          : result.status === 'error'
            ? 'studentCreditFailed'
            : 'studentCreditUnavailable'
      toast({
        type: result.status === 'success' ? 'success' : result.status === 'error' ? 'error' : 'info',
        title: t(titleKey),
        description: result.message,
      })
      await reloadAccounts(false).catch(() => undefined)
      await refreshAccountsInBatches([id]).catch(() => undefined)
    })
  }

  async function onSaveSettings(id: string, input: {
    name: string
    max_inflight: number
    priority: number
    proxy_url: string
    no_cooldown: boolean
    available_start: string
    available_end: string
    available_timezone: string
    available_days: string
  }) {
    if (!id) throw new Error(t('accountNameRequired'))
    setNameById((current) => ({ ...current, [id]: input.name }))
    setInflightById((current) => ({ ...current, [id]: input.max_inflight }))
    setPriorityById((current) => ({ ...current, [id]: input.priority }))
    setAccountBusy(id, 'settings')
    try {
      await updateAccount(id, input)
      if (accounts.some((account) => account.id === id && account.provider === 'custom')) {
        await refreshAccount(id, { quota: true }).catch(() => undefined)
      }
      await reloadAccounts(false)
    } catch (error) {
      throw error instanceof Error ? error : new Error(String(error))
    } finally {
      clearAccountBusy(id, 'settings')
      setNameById((current) => {
        const next = { ...current }
        delete next[id]
        return next
      })
      setInflightById((current) => {
        const next = { ...current }
        delete next[id]
        return next
      })
      setPriorityById((current) => {
        const next = { ...current }
        delete next[id]
        return next
      })
    }
  }

  return (
    <div className="space-y-4">
      {checkinError ? <PageAlert title={checkinError} /> : null}
      <section data-gsap-reveal className="flex flex-wrap items-center gap-2">
        {rows.length ? (
          <>
            <FilterToggle
              value={filter}
              onChange={(next) => setFilter(next as AccountFilter)}
              ariaLabel={t('accountStatusFilter')}
              options={[
                { id: 'all', label: <>{t('filterAll')}<span className="mono text-muted">{statusCounts.all}</span></> },
                { id: 'available', label: <>{t('availableAccounts')}<span className="mono text-muted">{statusCounts.available}</span></> },
                { id: 'attention', label: <>{t('needsAttention')}<span className={`mono ${statusCounts.attention ? 'text-danger' : 'text-muted'}`}>{statusCounts.attention}</span></> },
                { id: 'disabled', label: <>{t('disabled')}<span className="mono text-muted">{statusCounts.disabled}</span></> },
              ]}
            />
            <Select
              className="w-48"
              aria-label={t('providerFilterAll')}
              value={providerFilter || ALL_PROVIDERS}
              onChange={(next) => {
                if (typeof next === 'string') setProviderFilter(next === ALL_PROVIDERS ? '' : next)
              }}
            >
              <Select.Trigger className="items-center">
                <Select.Value className="min-w-0 truncate" />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id={ALL_PROVIDERS} textValue={t('providerFilterAll')}>
                    <Label className="flex items-center gap-2">{t('providerFilterAll')}<span className="mono text-muted">{rows.length}</span></Label>
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {providerCounts.map(([provider, count]) => (
                    <ListBox.Item key={provider} id={provider} textValue={accountProviderFamilyLabel(provider, t)}>
                      <Label className="flex items-center gap-2"><ProviderMark provider={provider} size={13} />{accountProviderFamilyLabel(provider, t)}<span className="mono text-muted">{count}</span></Label>
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>
            <SearchBar
              className="w-full sm:w-60"
              value={query}
              onChange={setQuery}
              placeholder={t('searchAccounts')}
              ariaLabel={t('searchAccounts')}
            />
          </>
        ) : null}
        <div className="flex w-full flex-wrap items-center justify-end gap-2 sm:ml-auto sm:w-auto">
          <Button size="sm" variant="secondary" isPending={bundleExporting} isDisabled={batchImporting || batchConfirmOpen || bundleImporting || bundleConfirmOpen} onPress={() => void onExportAll()}>
            <DownloadSimple size={14} />{t('exportAll')}
          </Button>
          {/*
            Separate file picker for full account migration bundles. Kept
            distinct from the credential "batch import" below on purpose.
          */}
          <label
            htmlFor="accounts-bundle-import-file"
            className={`button button--sm button--secondary inline-flex items-center gap-1.5 ${
              bundleImporting || bundleConfirmOpen || batchImporting || batchConfirmOpen || bundleExporting ? 'pointer-events-none opacity-60' : 'cursor-pointer'
            }`}
          >
            {bundleImporting ? <BrandMark size={14} loading /> : <DownloadSimple size={14} />}
            {t('importAll')}
          </label>
          <input
            id="accounts-bundle-import-file"
            type="file"
            accept=".json,application/json,text/json"
            disabled={bundleImporting || bundleConfirmOpen || batchImporting || batchConfirmOpen || bundleExporting}
            className="sr-only"
            onChange={(event) => void onBundleImportFile(event)}
          />
          <Button size="sm" variant="secondary" isPending={checkinAllRunning} isDisabled={quotaRefreshing} onPress={() => void onCheckinAll()}>
            <CalendarCheck size={14} />{t('checkinAll')}
          </Button>
          <Button size="sm" variant="secondary" isPending={quotaRefreshing} isDisabled={checkinAllRunning} onPress={() => void onRefreshAccountStatus()}>
            <ArrowsClockwise size={14} />{t('updateAccountStatus')}
          </Button>
          {/*
            Mobile Safari ignores programmatic input.click() from React Aria
            onPress when the file input is display:none. Associate a real
            label with an sr-only input so the picker opens from a direct
            user gesture (same detect → confirm → WorkBuddy path).
          */}
          <label
            htmlFor="accounts-batch-import-file"
            className={`button button--sm button--secondary inline-flex items-center gap-1.5 ${
              batchImporting || batchConfirmOpen || bundleImporting || bundleConfirmOpen || bundleExporting ? 'pointer-events-none opacity-60' : 'cursor-pointer'
            }`}
          >
            {batchImporting ? <BrandMark size={14} loading /> : <UploadSimple size={14} />}
            {t('batchImport')}
          </label>
          <input
            id="accounts-batch-import-file"
            type="file"
            accept=".json,application/json,text/json"
            disabled={batchImporting || batchConfirmOpen || bundleImporting || bundleConfirmOpen || bundleExporting}
            className="sr-only"
            onChange={(event) => void onBatchImportFile(event)}
          />
          <Button size="sm" onPress={() => setAddOpen(true)}><Plus size={14} />{t('addAccount')}</Button>
        </div>
      </section>

      {addOpen ? (
        <Suspense fallback={null}>
          <AddAccountModal isOpen onClose={() => setAddOpen(false)} onAdded={() => { toast({ type: 'success', title: t('toastAccountAdded') }); void reloadAccounts(false) }} />
        </Suspense>
      ) : null}
      {bundleConfirmOpen ? (
        <Suspense fallback={null}>
          <AccountBundleImportModal
            isOpen
            bundle={bundleImportData}
            fileName={bundleImportFileName}
            isPending={bundleImporting}
            t={t}
            onClose={closeBundleConfirm}
            onConfirm={() => { void onBundleImportConfirm() }}
          />
        </Suspense>
      ) : null}
      {batchConfirmOpen ? (
        <Suspense fallback={null}>
          <BatchImportConfirmModal
            isOpen
            detection={batchDetection}
            fileName={batchFileName}
            isPending={batchImporting}
            t={t}
            onClose={closeBatchConfirm}
            onConfirm={(region) => { void onBatchImportConfirm(region) }}
          />
        </Suspense>
      ) : null}
      {modelsId ? (
        <Suspense fallback={null}>
          <AccountModelsModal key={modelsId} account={modelsAccount} t={t} onClose={() => setModelsId(null)} />
        </Suspense>
      ) : null}
      {checkinHistoryId ? (
        <Suspense fallback={null}>
          <AccountCheckinRecordsModal key={checkinHistoryId} account={checkinHistoryAccount} t={t} onClose={() => setCheckinHistoryId(null)} />
        </Suspense>
      ) : null}
      {editId ? (
        <Suspense fallback={null}>
          <EditAccountModal
            key={editId}
            account={editAccount}
            busy={busyById[editId] === 'settings'}
            t={t}
            onClose={() => setEditId(null)}
            onSave={(input) => onSaveSettings(editId, input)}
          />
        </Suspense>
      ) : null}
      {confirmAccount ? (
        <Suspense fallback={null}>
          <ConfirmDialog
            isOpen
            title={t('delete')}
            description={t('deleteAccountConfirm', { name: confirmAccount.name || confirmAccount.id })}
            confirmLabel={t('delete')}
            cancelLabel={t('cancel')}
            closeLabel={t('close')}
            isPending={Boolean(confirmId && busyById[confirmId] === 'delete')}
            onClose={() => setConfirmId(null)}
            onConfirm={() => {
              const id = confirmAccount.id
              setConfirmId(null)
              void run(id, 'delete', async () => {
                await deleteAccount(id)
                await reloadAccounts(false)
              }).then((ok) => {
                if (ok) toast({ type: 'success', title: t('toastAccountDeleted') })
              })
            }}
          />
        </Suspense>
      ) : null}


      {!hasAccounts ? (
        <div className="space-y-3">
          <EmptyPanel
            className="rounded-3xl bg-surface-secondary"
            icon={<BrandMark size={28} />}
            title={t('noAccounts')}
            hint={t('accountEmptyHint')}
            action={<Button size="sm" onPress={() => setAddOpen(true)}><Plus size={14} />{t('addAccount')}</Button>}
          />
          <div className="text-center">
            <CaiaiSoftLink />
          </div>
        </div>
      ) : null}

      {hasAccounts && !filteredRows.length ? (
        <EmptyPanel
          className="rounded-3xl bg-surface-secondary"
          icon={<MagnifyingGlass size={22} />}
          title={t('noAccountsMatch')}
          action={<Button size="sm" variant="ghost" onPress={() => { setQuery(''); setFilter('all'); setProviderFilter('') }}>{t('clearFilters')}</Button>}
        />
      ) : null}

      <section className="grid auto-rows-[minmax(280px,auto)] gap-2.5 lg:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4">
        {pagedRows.map((account) => (
          <AccountCardRow
            key={account.id}
            account={account}
            coverage={coverageByAccount[account.id]}
            busyKind={busyById[account.id] || ''}
            authPanelOpen={authPanelId === account.id}
            browserLogin={browserLoginFor(account)}
            patLogin={patLoginFor(account)}
            authUrl={urlById[account.id] || ''}
            note={noteById[account.id] || ''}
            pat={patById[account.id] || ''}
            callbackUrl={callbackById[account.id] || ''}
            t={t}
            checkinDefaultTime={settings?.checkin_times[account.provider || '']}
            checkinTimezone={checkinTimezoneFor(account)}
            canCheckin={Boolean(checkinPolicyFor(account))}
            canClaimStudentCredit={account.provider === 'codearts'}
            canKiroOverage={account.provider === 'kiro'}
            checkinFeedback={checkinFeedbackById[account.id] ?? null}
            overageWritable={account.overage_writable !== false}
            onAction={onCardAction}
          />
        ))}
      </section>

      {filteredRows.length ? (
        <ListPager
          total={filteredRows.length}
          page={currentPage}
          pageCount={pageCount}
          pageSize={pageSize}
          pageSizes={ACCOUNT_PAGE_SIZES}
          loading={false}
          pageSizeLabel={t('logsPageSize')}
          pageLabel={t('logsPage', { page: currentPage, pages: pageCount })}
          prevLabel={t('logsPrevPage')}
          nextLabel={t('logsNextPage')}
          onPage={setPage}
          onPageSize={setPageSize}
        />
      ) : null}
    </div>
  )
}
