import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Card, Tab, Table, Tabs, type TableSortDirection } from '@heroui/react'
import { ChartBar } from '@phosphor-icons/react/dist/csr/ChartBar'
import { Cube } from '@phosphor-icons/react/dist/csr/Cube'
import { Stack } from '@phosphor-icons/react/dist/csr/Stack'
import { UsersThree } from '@phosphor-icons/react/dist/csr/UsersThree'
import { fetchRequestStats, type RequestStats, type RequestStatsDim, type RequestStatsNamed } from '@/api/logs'
import { fetchAccounts } from '@/api/overview'
import type { Overview } from '@/api/types'
import { CountUp } from '@/components/overview/CountUp'
import { StatsWindowControls } from '@/components/overview/StatsWindowControls'
import { BlurCrossfade } from '@/components/motion/BlurCrossfade'
import { UsageShare } from '@/components/usage/UsageShare'
import { ExpiryDistribution } from '@/components/overview/ExpiryDistribution'
import { STATS_WINDOW_LABEL, statsQuery, type StatsWindow } from '@/lib/statsWindow'
import { ProviderMark } from '@/components/ProviderMark'
import { FilterSearchSelect } from '@/components/ui/FilterSearchSelect'
import { PageAlert } from '@/components/ui/PageAlert'
import { SkeletonBlock } from '@/components/ui/PageSkeletons'
import type { DateRangeValue } from '@/components/ui/timeRange'
import { useI18n } from '@/hooks/useI18n'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { useApiKeyOptions } from '@/hooks/useApiKeyOptions'
import { formatCompact, formatCredits, formatLatency, formatPercent, requestCompletionRate } from '@/lib/format'
import { logsHref } from '@/lib/logsLink'
import { accountProviderFamilyLabel } from '@/lib/provider'
import { UsageCostPanel } from '@/components/usage/UsageCostPanel'
import { ProviderCreditsModal, type ProviderCreditRow } from '@/components/usage/ProviderCreditsModal'

/** Rows per dimension; the server caps limit at 500. */
const USAGE_LIMIT = 500

type PageTab = 'stats' | 'cost'

type UsageSortKey = 'label' | 'count' | 'success' | 'p95' | 'tokens' | 'credits' | 'cache_write'

type UsageRow = {
  key: string
  label: string
  count: number
  success: number
  p95: number | null
  tokens: number
  prompt: number
  completion: number
  credits: number
  cache_write: number
  cache_read: number
  /** Logs filter for a drill-down, when the key is a real value. */
  filter?: Record<string, string>
  /** Model rows only: the same model split by serving provider. */
  providerCredits?: ProviderCreditRow[]
}

const DIM_FILTER: Record<RequestStatsDim, string> = { model: 'model', account: 'account', provider: 'provider' }

function toUsageRow(item: RequestStatsNamed, dim: RequestStatsDim, label: string, providerCredits?: ProviderCreditRow[]): UsageRow {
  const prompt = item.prompt_tokens ?? 0
  const completion = item.completion_tokens ?? 0
  const placeholder = item.key === '(unknown)' || item.key === '(unassigned)' || !item.key
  return {
    key: item.key,
    label,
    count: item.count,
    success: requestCompletionRate(item.ok, item.count, item.canceled),
    p95: item.latency_p95_ms ?? null,
    tokens: prompt + completion,
    prompt,
    completion,
    credits: item.credits ?? 0,
    cache_write: item.cache_write_tokens ?? 0,
    cache_read: item.cache_read_tokens ?? 0,
    filter: placeholder ? undefined : { [DIM_FILTER[dim]]: item.key },
    providerCredits,
  }
}

/** Model credit total is only meaningful with a single provider; otherwise
 *  the UI must open the provider split instead of summing incomparable units. */
function modelCreditValue(row: UsageRow) {
  const providers = row.providerCredits ?? []
  if (providers.length === 1) return providers[0].credits
  if (providers.length === 0) return row.credits
  return null
}

/** Stable sort; missing p95 always sorts last. */
function sortUsageRows(rows: UsageRow[], key: UsageSortKey, direction: TableSortDirection) {
  const sign = direction === 'ascending' ? 1 : -1
  return [...rows].sort((a, b) => {
    if (key === 'label') return sign * a.label.localeCompare(b.label)
    const av = a[key]
    const bv = b[key]
    if (av == null && bv == null) return 0
    if (av == null) return 1
    if (bv == null) return -1
    return sign * ((av as number) - (bv as number)) || a.label.localeCompare(b.label)
  })
}

export function UsagePage() {
  const { t } = useI18n()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const [pageTab, setPageTab] = useState<PageTab>('stats')
  const [dim, setDim] = useState<RequestStatsDim>('model')
  const [statsWindow, setStatsWindow] = useState<StatsWindow>('today')
  const [customRange, setCustomRange] = useState<DateRangeValue | null>(null)
  const [stats, setStats] = useState<RequestStats | null>(null)
  const [loading, setLoading] = useState(true)
  const [frameKey, setFrameKey] = useState('loading')
  const [shownDim, setShownDim] = useState<RequestStatsDim>('model')
  const [shownRequestKey, setShownRequestKey] = useState('')
  const [shareActive, setShareActive] = useState<string | null>(null)
  const [providerBreakdown, setProviderBreakdown] = useState<{ modelLabel: string; rows: ProviderCreditRow[] } | null>(null)
  const [error, setError] = useState('')
  const [accounts, setAccounts] = useState<NonNullable<Overview['accounts']>>([])
  const [sortKey, setSortKey] = useState<UsageSortKey>('count')
  const [sortDirection, setSortDirection] = useState<TableSortDirection>('descending')
  const [apiKeyFilter, setApiKeyFilter] = useState(() => new URLSearchParams(window.location.search).get('api_key') ?? '')
  const { options: apiKeyOptions } = useApiKeyOptions()
  const requestRef = useRef(0)
  // Only one of the two row layouts is mounted: with the server cap at 500
  // rows, keeping the desktop table and the mobile cards alive together made
  // every hover on the share bar re-render 1000 rows.
  const isDesktop = useMediaQuery('(min-width: 768px)')

  // The key filter lives in the URL so a refresh or a shared link keeps it.
  // Only api_key is mirrored; the window and dimension stay page state.
  const searchString = searchParams.toString()
  const lastKeyUrlRef = useRef(searchString)
  useEffect(() => {
    if (searchString === lastKeyUrlRef.current) return
    lastKeyUrlRef.current = searchString
    setApiKeyFilter(new URLSearchParams(searchString).get('api_key') ?? '')
  }, [searchString])
  const desiredKeyUrl = apiKeyFilter ? `api_key=${encodeURIComponent(apiKeyFilter)}` : ''
  useEffect(() => {
    if (desiredKeyUrl === lastKeyUrlRef.current) return
    lastKeyUrlRef.current = desiredKeyUrl
    setSearchParams(desiredKeyUrl, { replace: true })
  }, [desiredKeyUrl, setSearchParams])

  useEffect(() => {
    let cancelled = false
    void fetchAccounts(false).then((result) => { if (!cancelled) setAccounts(result.data || []) }).catch(() => {})
    return () => { cancelled = true }
  }, [])

  const customFrom = customRange?.start?.toString() ?? ''
  const customTo = customRange?.end?.toString() ?? ''
  const requestKey = [dim, statsWindow, customFrom, customTo, apiKeyFilter].join('\0')
  useEffect(() => {
    const query = statsQuery(statsWindow, customRange)
    if (!query) {
      setLoading(false)
      return
    }
    const version = ++requestRef.current
    const nextKey = `${statsWindow}|${customFrom}|${customTo}`
    const nextDim = dim
    const nextRequestKey = requestKey
    setLoading(true)
    void fetchRequestStats({ ...query, dim: [dim], limit: USAGE_LIMIT, api_key: apiKeyFilter || undefined })
      .then((data) => {
        if (version !== requestRef.current) return
        setStats(data)
        setError('')
        setFrameKey(nextKey)
        setShownDim(nextDim)
        setShownRequestKey(nextRequestKey)
      })
      .catch((err) => {
        if (version !== requestRef.current) return
        setStats(null)
        setError(err instanceof Error ? err.message : String(err))
      })
      .finally(() => { if (version === requestRef.current) setLoading(false) })
    // customRange is tracked through its string form.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dim, statsWindow, customFrom, customTo, apiKeyFilter, requestKey])

  const rows = useMemo(() => {
    const names = new Map(accounts.map((account) => [account.id, account.name || account.id]))
    const source = dim === 'model' ? stats?.models : dim === 'account' ? stats?.accounts : stats?.providers
    const mapped = (source ?? []).map((item) => {
      const label = item.key === '(unknown)' ? t('statsUnknown')
        : item.key === '(unassigned)' ? t('statsUnassigned')
          : dim === 'account' ? names.get(item.key) || item.key
            : dim === 'provider' ? accountProviderFamilyLabel(item.key, t)
              : item.key
      const providerCredits = dim === 'model'
        ? (stats?.model_providers?.[item.key] ?? []).map((provider) => ({
          provider: provider.key,
          requests: provider.count,
          tokens: (provider.prompt_tokens ?? 0) + (provider.completion_tokens ?? 0),
          credits: provider.credits ?? 0,
        }))
        : undefined
      return toUsageRow(item, dim, label, providerCredits)
    })
    return sortUsageRows(mapped, sortKey, sortDirection)
  }, [stats, dim, accounts, sortKey, sortDirection, t])

  function openProviderCredits(row: UsageRow) {
    if (!row.providerCredits?.length) return
    setProviderBreakdown({ modelLabel: row.label, rows: row.providerCredits })
  }

  const totals = stats?.totals
  const completionRate = totals?.completion_rate ?? (totals ? requestCompletionRate(totals.ok, totals.requests, totals.canceled) : 0)
  const tokens = stats?.tokens
  // A selection change renders once before the effect sets `loading`; treat
  // stats from a different dim/window/key as pending so old rows never flash
  // under the new selection (and dim=model responses lack the other lists).
  const pending = loading || (stats !== null && shownRequestKey !== requestKey)

  /**
   * Drill-down from a usage row to the logs list for the same window. The
   * current key filter rides along, otherwise the logs page would show every
   * key's requests under numbers that were computed for one key.
   */
  function openLogsFor(row: UsageRow) {
    if (!stats || !row.filter) return
    const filters: Record<string, string | undefined> = { ...row.filter, api_key: apiKeyFilter || undefined }
    navigate(logsHref(filters, stats.window.from, stats.window.to))
  }

  const columns: Array<{ id: UsageSortKey; label: string; numeric?: boolean }> = [
    { id: 'label', label: t(dim === 'model' ? 'logsColModel' : dim === 'account' ? 'logsColAccount' : 'logsColProvider') },
    { id: 'count', label: t('usageColRequests'), numeric: true },
    { id: 'success', label: t('usageColSuccess'), numeric: true },
    { id: 'p95', label: t('statsLatencyP95'), numeric: true },
    { id: 'tokens', label: t('usageColTokens'), numeric: true },
    { id: 'cache_write', label: t('usageColCacheWrite'), numeric: true },
    { id: 'credits', label: t('usageColCredits'), numeric: true },
  ]

  const statsBody = (
    <>
      <section className="flex flex-wrap items-center justify-end gap-3 pb-1">
        <StatsWindowControls
          value={statsWindow}
          onChange={setStatsWindow}
          custom={customRange}
          onCustomChange={setCustomRange}
          onBusy={() => setLoading(true)}
          t={t}
        />
      </section>

      {error ? <PageAlert title={t('failedStats', { msg: error })} /> : null}

      <BlurCrossfade id={stats ? frameKey : 'loading'}>
      <section className="grid gap-3 sm:grid-cols-2 sm:gap-4 xl:grid-cols-5">
        {([
          { label: t('usageColRequests'), text: totals ? formatCompact(totals.requests) : '—', detail: t('statsWindowHint', { window: t(STATS_WINDOW_LABEL[statsWindow]) }), roll: totals ? { value: totals.requests, kind: 'compact' as const } : null },
          { label: t('usageColSuccess'), text: totals ? formatPercent(completionRate) : '—', detail: totals ? `${totals.ok} / ${Math.max(0, totals.requests - totals.canceled)}` : '', roll: totals ? { value: completionRate, kind: 'percent' as const } : null },
          { label: t('usageColTokens'), text: tokens ? formatCompact(tokens.total) : '—', detail: tokens ? `${formatCompact(tokens.prompt)} / ${formatCompact(tokens.completion)}` : '', roll: tokens ? { value: tokens.total, kind: 'compact' as const } : null },
          { label: t('usageColCacheWrite'), text: tokens ? formatCompact(tokens.cache_write ?? 0) : '—', detail: tokens ? `${t('chartCacheRead')} ${formatCompact(tokens.cache_read)}` : '', roll: tokens ? { value: tokens.cache_write ?? 0, kind: 'compact' as const } : null },
          { label: t('usageColCredits'), text: totals ? formatCredits(totals.credits ?? 0) : '—', detail: t('usageCreditsHint'), roll: null },
        ]).map((item) => (
          <Card key={item.label} className="gap-0 p-4">
            <div className="text-body text-muted">{item.label}</div>
            <div className="tabular mt-1.5 text-section font-semibold">
              {!stats || pending ? <SkeletonBlock className="h-5 w-16" /> : item.roll ? <CountUp value={item.roll.value} kind={item.roll.kind} /> : item.text}
            </div>
            <div className="mono mt-1 truncate text-caption text-muted">{!stats || pending ? <SkeletonBlock className="h-3 w-24" /> : item.detail || '\u00a0'}</div>
          </Card>
        ))}
      </section>
      </BlurCrossfade>

      <Card className="overflow-hidden p-0">
        {/*
          The dimension switcher is a real tab set, so its selected tab must
          own a panel. Without one React Aria leaves a dangling aria-controls
          reference on the selected tab, which is an ARIA validity error.
        */}
        <Tabs selectedKey={dim} onSelectionChange={(key) => setDim(String(key) as RequestStatsDim)}>
          <div className="flex flex-col gap-3 border-b border-separator px-5 py-3 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
            <Tabs.ListContainer className="w-fit">
              <Tabs.List aria-label={t('usageTitle')}>
                <Tab id="model" className="gap-1.5 whitespace-nowrap"><Cube size={14} />{t('usageByModel')}</Tab>
                <Tab id="account" className="gap-1.5 whitespace-nowrap"><UsersThree size={14} />{t('usageByAccount')}</Tab>
                <Tab id="provider" className="gap-1.5 whitespace-nowrap"><Stack size={14} />{t('usageByProvider')}</Tab>
              </Tabs.List>
            </Tabs.ListContainer>
            <span className="mono text-caption text-muted">{!stats || pending ? '' : t('usageRowCount', { count: rows.length })}</span>
          </div>
          {/*
            The panel id must follow the selected tab. React Aria fixes a
            panel's DOM id at mount, so remount it when the dimension changes;
            otherwise the tab keeps pointing at a stale aria-controls target.
          */}
          <Tabs.Panel key={dim} id={dim}>
        {!pending && rows.some((row) => row.count > 0) ? (
          <div className="border-b border-separator">
            <BlurCrossfade id={shownDim}>
              <UsageShare
                parts={rows.map((row) => ({ id: row.key, label: row.label, value: row.count }))}
                totalLabel={t('usageColRequests')}
                otherLabel={t('usageShareOther')}
                format={formatCompact}
                onOpen={(id) => {
                  const row = rows.find((item) => item.key === id)
                  if (row) openLogsFor(row)
                }}
                onActiveChange={setShareActive}
              />
            </BlurCrossfade>
          </div>
        ) : null}
        {pending ? (
          <>
            <div className="divide-y divide-separator md:hidden" aria-busy="true">
              {Array.from({ length: 4 }, (_, index) => (
                <div key={index} className="space-y-3 px-5 py-4">
                  <SkeletonBlock className="h-4 w-40" />
                  <div className="grid grid-cols-2 gap-x-4 gap-y-3">
                    {Array.from({ length: 4 }, (_, cell) => (
                      <div key={cell} className="space-y-1.5">
                        <SkeletonBlock className="h-3 w-12" />
                        <SkeletonBlock className="h-4 w-16" />
                      </div>
                    ))}
                  </div>
                </div>
              ))}
            </div>
            <div className="hidden divide-y divide-separator md:block" aria-busy="true">
              {Array.from({ length: 6 }, (_, index) => (
                <div key={index} className="flex items-center gap-6 px-5 py-3.5">
                  <SkeletonBlock className="h-4 w-40" />
                  <div className="flex-1" />
                  {Array.from({ length: 6 }, (_, cell) => <SkeletonBlock key={cell} className="h-4 w-14" />)}
                </div>
              ))}
            </div>
          </>
        ) : rows.length === 0 ? (
          <div className="flex items-center gap-2 px-5 py-10 text-body text-muted"><ChartBar size={16} />{t('usageEmpty')}</div>
        ) : (
          <>
            {isDesktop ? null : <div className="divide-y divide-separator md:hidden">
              {rows.map((row) => {
                const clickable = Boolean(row.filter && stats)
                const creditNeedsBreakdown = dim === 'model' && (row.providerCredits?.length ?? 0) > 1
                const metrics: Array<{ label: string; value: string; tone?: string; sub?: string; creditAction?: boolean }> = [
                  { label: t('usageColRequests'), value: String(row.count) },
                  { label: t('usageColSuccess'), value: formatPercent(row.success), tone: row.success < 0.9 ? 'text-warning' : undefined },
                  { label: t('statsLatencyP95'), value: formatLatency(row.p95) },
                  { label: t('usageColTokens'), value: formatCompact(row.tokens), sub: `${formatCompact(row.prompt)} / ${formatCompact(row.completion)}` },
                  { label: t('usageColCacheWrite'), value: formatCompact(row.cache_write) },
                  {
                    label: t('usageColCredits'),
                    value: creditNeedsBreakdown ? '' : formatCredits(modelCreditValue(row)),
                    creditAction: creditNeedsBreakdown,
                  },
                ]
                return (
                  <article
                    key={row.key}
                    className={`space-y-3 px-5 py-4 ${clickable ? 'cursor-pointer' : ''} ${shareActive === row.key ? 'usage-row--hot' : ''}`}
                    onClick={clickable ? () => openLogsFor(row) : undefined}
                    onKeyDown={clickable ? (event) => {
                      if (event.key === 'Enter' || event.key === ' ') {
                        event.preventDefault()
                        openLogsFor(row)
                      }
                    } : undefined}
                    role={clickable ? 'button' : undefined}
                    tabIndex={clickable ? 0 : undefined}
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      {dim === 'provider' && row.filter ? <ProviderMark provider={row.key} size={14} /> : null}
                      <span className="truncate text-body font-medium">{row.label}</span>
                    </div>
                    {dim === 'account' && row.label !== row.key ? <div className="mono truncate text-caption text-muted">{row.key}</div> : null}
                    <div className="grid grid-cols-2 gap-x-4 gap-y-3">
                      {metrics.map((metric) => (
                        <div key={metric.label} className="min-w-0 space-y-1">
                          <div className="text-caption text-muted">{metric.label}</div>
                          {metric.creditAction ? (
                            <button
                              type="button"
                              className="text-left text-body font-medium text-accent hover:underline"
                              onClick={(event) => {
                                event.stopPropagation()
                                openProviderCredits(row)
                              }}
                              onKeyDown={(event) => event.stopPropagation()}
                            >
                              {t('usageProviderCreditsView', { n: row.providerCredits?.length ?? 0 })}
                            </button>
                          ) : (
                            <div className={`mono text-body ${metric.tone ?? 'text-foreground'}`}>{metric.value}</div>
                          )}
                          {'sub' in metric && metric.sub ? <div className="mono text-caption text-muted">{metric.sub}</div> : null}
                        </div>
                      ))}
                    </div>
                  </article>
                )
              })}
            </div>}
            {isDesktop ? <Table className="usage-table hidden md:block">
              <Table.ScrollContainer className="min-w-0 overflow-x-auto">
                <Table.Content
                  aria-label={t('usageTitle')}
                  className="min-w-[48rem]"
                  sortDescriptor={{ column: sortKey, direction: sortDirection }}
                  onSortChange={(next) => {
                    setSortKey(String(next.column) as UsageSortKey)
                    setSortDirection(next.direction)
                  }}
                >
                  <Table.Header>
                    {columns.map((column) => (
                      <Table.Column key={column.id} id={column.id} allowsSorting isRowHeader={column.id === 'label'} className={column.numeric ? 'text-right' : undefined}>
                        {({ sortDirection: direction }) => (
                          <Table.SortableColumnHeader sortDirection={direction} className={column.numeric ? 'justify-end' : undefined}>
                            {column.label}
                          </Table.SortableColumnHeader>
                        )}
                      </Table.Column>
                    ))}
                  </Table.Header>
                  <Table.Body>
                    {rows.map((row) => (
                      <Table.Row
                        key={row.key}
                        id={row.key}
                        className={[row.filter && stats ? 'cursor-pointer' : '', shareActive === row.key ? 'usage-row--hot' : ''].filter(Boolean).join(' ') || undefined}
                        onAction={row.filter && stats ? () => openLogsFor(row) : undefined}
                      >
                        <Table.Cell>
                          <div className="flex min-w-0 items-center gap-2">
                            {dim === 'provider' && row.filter ? <ProviderMark provider={row.key} size={14} /> : null}
                            <span className="truncate text-body font-medium">{row.label}</span>
                            {dim === 'account' && row.label !== row.key ? <span className="mono truncate text-caption text-muted">{row.key}</span> : null}
                          </div>
                        </Table.Cell>
                        <Table.Cell className="mono text-right text-body">{row.count}</Table.Cell>
                        <Table.Cell className="mono text-right text-body">
                          <span className={row.success < 0.9 ? 'text-warning' : undefined}>{formatPercent(row.success)}</span>
                        </Table.Cell>
                        <Table.Cell className="mono text-right text-body">{formatLatency(row.p95)}</Table.Cell>
                        <Table.Cell className="text-right">
                          <div className="mono text-body">{formatCompact(row.tokens)}</div>
                          <div className="mono text-caption text-muted">{formatCompact(row.prompt)} / {formatCompact(row.completion)}</div>
                        </Table.Cell>
                        <Table.Cell className="mono text-right text-body">{formatCompact(row.cache_write)}</Table.Cell>
                        <Table.Cell className="text-right">
                          {dim === 'model' && (row.providerCredits?.length ?? 0) > 1 ? (
                            <button
                              type="button"
                              className="text-right text-body font-medium text-accent hover:underline"
                              onClick={(event) => {
                                event.stopPropagation()
                                openProviderCredits(row)
                              }}
                              onKeyDown={(event) => event.stopPropagation()}
                            >
                              {t('usageProviderCreditsView', { n: row.providerCredits?.length ?? 0 })}
                            </button>
                          ) : (
                            <span className="mono text-body">{formatCredits(modelCreditValue(row))}</span>
                          )}
                        </Table.Cell>
                      </Table.Row>
                    ))}
                  </Table.Body>
                </Table.Content>
              </Table.ScrollContainer>
            </Table> : null}
          </>
        )}
          </Tabs.Panel>
        </Tabs>
      </Card>

      <ProviderCreditsModal
        isOpen={providerBreakdown !== null}
        onClose={() => setProviderBreakdown(null)}
        modelLabel={providerBreakdown?.modelLabel ?? ''}
        rows={providerBreakdown?.rows ?? []}
        t={t}
      />

      <ExpiryDistribution accounts={accounts} t={t} />
    </>
  )

  return (
    <div className="space-y-6 sm:space-y-6">
      <section className="flex flex-wrap items-center justify-end gap-3 pb-1">
        <FilterSearchSelect
          ariaLabel={t('logsColApiKey')}
          value={apiKeyFilter}
          onChange={setApiKeyFilter}
          options={apiKeyOptions}
          allLabel={t('logsFilterApiKeyAll')}
          searchPlaceholder={t('logsSearchApiKey')}
          emptyLabel={t('logsNoFilterOptions')}
        />
      </section>

      <Tabs selectedKey={pageTab} onSelectionChange={(key) => setPageTab(String(key) as PageTab)}>
        <Tabs.ListContainer className="w-fit">
          <Tabs.List aria-label={t('usageTitle')}>
            <Tab id="stats" className="gap-1.5 whitespace-nowrap">
              {t('usageStatsTab')}
            </Tab>
            <Tab id="cost" className="gap-1.5 whitespace-nowrap">
              {t('usageCostTab')}
            </Tab>
          </Tabs.List>
        </Tabs.ListContainer>

        <Tabs.Panel id="stats" className="space-y-6 pt-5">
          {statsBody}
        </Tabs.Panel>
        <Tabs.Panel id="cost" className="pt-5">
          <UsageCostPanel apiKeyFilter={apiKeyFilter} />
        </Tabs.Panel>
      </Tabs>
    </div>
  )
}
