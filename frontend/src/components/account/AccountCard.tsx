import { CopyIcon } from '@/components/motion/CopyIcon'
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { useSharedClock } from '@/hooks/useSharedClock'
import { Button, Card, Chip, Dropdown, Input, Label, TextArea, TextField, Tooltip } from '@heroui/react'
import { ArrowClockwise } from '@phosphor-icons/react/dist/csr/ArrowClockwise'
import { ArrowCounterClockwise } from '@phosphor-icons/react/dist/csr/ArrowCounterClockwise'
import { ArrowSquareOut } from '@phosphor-icons/react/dist/csr/ArrowSquareOut'
import { CalendarCheck } from '@phosphor-icons/react/dist/csr/CalendarCheck'
import { CheckCircle } from '@phosphor-icons/react/dist/csr/CheckCircle'
import { Copy } from '@phosphor-icons/react/dist/csr/Copy'
import { Cube } from '@phosphor-icons/react/dist/csr/Cube'
import { DotsThreeVertical } from '@phosphor-icons/react/dist/csr/DotsThreeVertical'
import { GraduationCap } from '@phosphor-icons/react/dist/csr/GraduationCap'
import { Key } from '@phosphor-icons/react/dist/csr/Key'
import { ListBullets } from '@phosphor-icons/react/dist/csr/ListBullets'
import { PencilSimple } from '@phosphor-icons/react/dist/csr/PencilSimple'
import { ShieldCheck } from '@phosphor-icons/react/dist/csr/ShieldCheck'
import { Timer } from '@phosphor-icons/react/dist/csr/Timer'
import { TrashSimple } from '@phosphor-icons/react/dist/csr/TrashSimple'
import { WarningCircle } from '@phosphor-icons/react/dist/csr/WarningCircle'
import { XCircle } from '@phosphor-icons/react/dist/csr/XCircle'
import gsap from 'gsap'
import { ProviderMark } from '@/components/ProviderMark'
import { CompactSwitch } from '@/components/ui/CompactSwitch'
import { KiroOverageRow } from '@/components/account/KiroOverageRow'
import { QuotaMeter } from '@/components/account/QuotaMeter'
import { RuntimeMeter } from '@/components/account/RuntimeMeter'
import {
  accountState,
  accountErrorPresentation,
  checkedInToday,
  accountCooldownParts,
  cooldownLabel,
  modelCooldownEntries,
  quotaHasMeter,
  type AccountRow,
} from '@/lib/account'
import { accountSchedule, scheduleNextOpen } from '@/lib/schedule'
import { accountProviderLabel } from '@/lib/provider'
import { copyText } from '@/lib/clipboard'
import type { ModelCoverageAccount } from '@/api/types'

export type AccountBusyKind = 'create' | 'import' | 'device' | 'pat' | 'callback' | 'rewarm' | 'refresh' | 'toggle' | 'delete' | 'export' | 'settings' | 'checkin' | 'clear-cooldown' | 'student-credit' | 'overage-pull' | 'overage-switch'

type Translate = (key: string, vars?: Record<string, string | number>) => string

// Provider check-in timestamps belong to the upstream/server calendar, not the
// browser PC's zone. Format them in the provider zone so a laptop set to
// another region still shows the same server wall clock.
function formatCheckinMoment(value: string, timezone: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  try {
    return new Intl.DateTimeFormat(undefined, {
      dateStyle: 'medium',
      timeStyle: 'medium',
      timeZone: timezone,
    }).format(date)
  } catch {
    return date.toLocaleString()
  }
}

// Transient check-in feedback pushed from the page after a manual check-in.
// `kind` selects the glyph/colour; `message` is the raw upstream error text
// (only present for failures) and may be truncated in the UI with a copy button.
export type CheckinFeedback = {
  kind: 'success' | 'already' | 'skipped' | 'error'
  message?: string
}

type Props = {
  account: AccountRow
  coverage?: ModelCoverageAccount
  busyKind: AccountBusyKind | ''
  authPanelOpen: boolean
  authUrl?: string
  note?: string
  pat: string
  t: Translate
  /** Provider descriptor says browser/OAuth device login is available. */
  browserLogin?: boolean
  /** Provider descriptor says pasted-token (PAT/API key) login is available. */
  patLogin?: boolean
  onPatChange: (value: string) => void
  onDeviceLogin: (loginMethod?: string) => void
  onPatLogin: () => void
  callbackUrl?: string
  onCallbackChange?: (value: string) => void
  onSubmitCallback?: () => void
  onExport: () => void
  onRefresh?: () => void
  onDelete: () => void
  onToggle: (selected: boolean) => void
  checkinDefaultTime?: string
  checkinTimezone?: string
  onToggleAutoCheckin?: (selected: boolean) => void
  onCheckin?: () => void
  onClaimStudentCredit?: () => void
  onViewCheckins?: () => void
  checkinFeedback?: CheckinFeedback | null
  onEdit: () => void
  onToggleAuthPanel: () => void
  onViewModels: () => void
  onClearCooldown?: (model?: string) => void
  onPullOverage?: () => void
  onToggleOverage?: (enabled: boolean) => void
  overageWritable?: boolean
}

function quotaPlaceholder(state: ReturnType<typeof accountState>, provider: string, region: string, quotaSupported: boolean | undefined, t: Translate) {
  // Never keep a ready provider on a perpetual "loading" state when its
  // adapter explicitly has no quota endpoint. The backend owns this capability.
  if (quotaSupported === false) return t('quotaUnsupported')
  // Zen has no public usage endpoint. A ready card must not sit on "loading".
  if (provider === 'opencode' && region === 'zen') return t('quotaUnavailable')
  if (state === 'hot' || state === 'ready' || state === 'loading' || state === 'starting') return t('quotaLoading')
  return t('quotaUnavailable')
}

function formatScheduleOpenAt(value: Date, timezone: string | undefined) {
  const zone = (timezone || '').trim()
  const opts: Intl.DateTimeFormatOptions = {
    weekday: 'short',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }
  if (zone) opts.timeZone = zone
  return new Intl.DateTimeFormat(undefined, opts).format(value)
}

function stateCopyFor(state: ReturnType<typeof accountState>, cooldown: string, t: Translate) {
  if (state === 'hot') return t('signedIn')
  if (state === 'ready') return t('ready')
  if (state === 'cooling') return cooldown ? `${t('cooling')} ${cooldown}` : t('cooling')
  if (state === 'scheduled') return t('scheduled')
  if (state === 'quota_exhausted') return t('quotaExceeded')
  if (state === 'loading') return t('quotaLoading')
  if (state === 'starting') return t('starting')
  if (state === 'unavailable') return t('quotaUnavailable')
  if (state === 'dead') return cooldown ? `${t('dead')} ${cooldown}` : t('dead')
  if (state === 'auth_failed') return t('authFailed')
  if (state === 'disabled') return t('disabled')
  return t('needQoderLogin')
}

export function AccountCard({
  account,
  coverage,
  busyKind,
  authPanelOpen,
  authUrl,
  note,
  pat,
  t,
  browserLogin = true,
  patLogin = true,
  onPatChange,
  onDeviceLogin,
  onPatLogin,
  callbackUrl,
  onCallbackChange,
  onSubmitCallback,
  onExport,
  onRefresh,
  onDelete,
  onToggle,
  checkinDefaultTime,
  checkinTimezone,
  onToggleAutoCheckin,
  onCheckin,
  onClaimStudentCredit,
  onViewCheckins,
  checkinFeedback = null,
  onEdit,
  onToggleAuthPanel,
  onViewModels,
  onClearCooldown,
  onPullOverage,
  onToggleOverage,
  overageWritable = true,
}: Props) {
  const chipRef = useRef<HTMLSpanElement>(null)
  const authRef = useRef<HTMLElement>(null)
  const [authCopied, setAuthCopied] = useState(false)
  const [idCopied, setIdCopied] = useState(false)
  const [cooldownsOpen, setCooldownsOpen] = useState(false)
  const cooldownsPanelId = useId()
  const lastStateRef = useRef<string | null>(null)
  const state = accountState(account)
  const cooldownParts = accountCooldownParts(account)
  const cooldown = cooldownParts.any || cooldownParts.upstream || cooldownParts.gateway
  const restartIn = cooldownLabel(account.next_restart_at)
  const modelCooldowns = modelCooldownEntries(account)
  const hasCooldown = state === 'cooling' || Boolean(cooldown) || modelCooldowns.length > 0
  const schedule = accountSchedule(account)
  const nextOpen = state === 'scheduled' ? scheduleNextOpen(schedule) : null
  const opensAtLabel = nextOpen ? formatScheduleOpenAt(nextOpen, schedule.timezone) : ''
  const coverageIssues = coverage ? (coverage.missing_enabled?.length || 0) : 0
  const coverageWarning = Boolean(coverage && (coverage.unknown_catalog || coverage.empty_catalog || coverage.stale_catalog || coverageIssues > 0))
  useSharedClock(Boolean(cooldown || restartIn || modelCooldowns.length || state === 'scheduled'))

  // Transient check-in feedback: a green check / yellow circle / red cross row
  // that the page pushes after a manual check-in. It shows for three seconds
  // and then disappears, regardless of whether the check-in succeeded.
  // The page creates a fresh object per check-in, so reference equality is
  // enough to know which notice has been dismissed. Both the visible notice
  // and the copied flag are derived during render; only the timer callback
  // and user events update state (never a synchronous setState in an effect).
  const [dismissed, setDismissed] = useState<CheckinFeedback | null>(null)
  const [copiedKey, setCopiedKey] = useState<CheckinFeedback | null>(null)
  const feedbackTimer = useRef<number | null>(null)
  const feedback: CheckinFeedback | null = checkinFeedback && checkinFeedback !== dismissed ? checkinFeedback : null
  const feedbackCopied = Boolean(feedback) && copiedKey === feedback
  useEffect(() => {
    if (!checkinFeedback) return
    if (feedbackTimer.current) window.clearTimeout(feedbackTimer.current)
    feedbackTimer.current = window.setTimeout(() => setDismissed(checkinFeedback), 3000)
    return () => {
      if (feedbackTimer.current) window.clearTimeout(feedbackTimer.current)
    }
  }, [checkinFeedback])
  const coolingLabel = cooldownParts.upstream && cooldownParts.gateway
    ? `${t('cooldownSourceUpstream')} ${cooldownParts.upstream} · ${t('cooldownSourceGateway')} ${cooldownParts.gateway}`
    : cooldownParts.upstream
      ? `${t('cooldownSourceUpstream')} ${cooldownParts.upstream}`
      : cooldownParts.gateway
        ? `${t('cooldownSourceGateway')} ${cooldownParts.gateway}`
        : cooldown
  const stateCopy = stateCopyFor(state, state === 'dead' ? restartIn : coolingLabel, t)
  const stateColor = state === 'hot' || state === 'ready'
    ? 'success'
    : state === 'cooling' || state === 'scheduled'
      ? 'warning'
      : state === 'quota_exhausted'
        ? 'danger'
      : state === 'login' || state === 'unavailable' || state === 'dead' || state === 'auth_failed'
        ? 'danger'
        : undefined
  const lastError = account.last_error || account.lastError
  const errorKind = account.last_error_kind || account.kind
  const errorPresentation = accountErrorPresentation(account)
  const provider = accountProviderLabel(account.provider, account.region, t)
  // The provider mark already names the family, so the header tag only carries
  // the region. The full provider label stays in the mark and tag tooltips.
  const region = String(account.region || '').toLowerCase()
  const regionLabel = region === 'cn' ? t('regionCN') : region === 'global' ? t('regionGlobal') : region === 'go' ? 'Go' : region === 'zen' ? 'Zen' : ''
  const identity = account.remote_uid || account.id
  const shortIdentity = identity.length > 12 ? identity.slice(0, 8) : identity
  const checkinStatus = account.last_checkin_status
  const checkinLabel = checkinStatus === 'success' ? 'checkinRecordSuccess' : checkinStatus === 'already' ? 'checkinRecordAlready' : checkinStatus === 'pending' ? 'checkinStatusPending' : checkinStatus === 'unknown' ? 'checkinStatusUnknown' : checkinStatus === 'skipped' ? 'checkinRecordSkipped' : checkinStatus === 'error' ? 'checkinRecordFailed' : 'lastCheckinNone'
  const checkedInCurrentDay = checkedInToday(account, checkinTimezone)
  const checkinSchedule = account.checkin_time || account.checkin_auto_time || checkinDefaultTime
  const checkinTimeZone = checkinTimezone && checkinTimezone !== 'Local' ? checkinTimezone : 'Asia/Shanghai'
  const syncedAt = account.last_checkin_synced_at ? formatCheckinMoment(account.last_checkin_synced_at, checkinTimeZone) : ''

  useLayoutEffect(() => {
    const chip = chipRef.current
    if (!chip) return
    const previous = lastStateRef.current
    lastStateRef.current = state
    if (!previous || previous === state) return

    const context = gsap.context(() => {
      const media = gsap.matchMedia()
      media.add('(prefers-reduced-motion: reduce)', () => {
        gsap.set(chip, { scale: 1, autoAlpha: 1 })
      })
      media.add('(prefers-reduced-motion: no-preference)', () => {
        gsap.fromTo(
          chip,
          { scale: 0.94, autoAlpha: 0.65 },
          { scale: 1, autoAlpha: 1, duration: 0.2, ease: 'power2.out', overwrite: true },
        )
      })
    }, chip)

    return () => context.revert()
  }, [state])

  useLayoutEffect(() => {
    const panel = authRef.current
    if (!panel || !authPanelOpen) return

    const context = gsap.context(() => {
      const media = gsap.matchMedia()
      media.add('(prefers-reduced-motion: reduce)', () => {
        gsap.set(panel, { autoAlpha: 1, y: 0 })
      })
      media.add('(prefers-reduced-motion: no-preference)', () => {
        gsap.fromTo(
          panel,
          { autoAlpha: 0, y: -6 },
          { autoAlpha: 1, y: 0, duration: 0.2, ease: 'power3.out', overwrite: true },
        )
      })
    }, panel)

    return () => context.revert()
  }, [authPanelOpen])

  // Refresh keeps the existing card mounted so the layout does not jump.
  // The refresh button spinner (busyKind === 'refresh') is the only visual
  // indicator; stale quota / status stay on screen until the new payload
  // arrives. Cards only mount a skeleton on the very first load.
  return (
    <Card
      data-gsap-reveal
      data-state={state}
      className="account-card overflow-hidden p-0"
    >
      <Card.Header className="flex-row items-start justify-between gap-2.5 px-4 pt-3.5 pb-2">
        <div className="flex min-w-0 items-center gap-2.5">
          <div className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-surface-tertiary" title={provider}>
            <ProviderMark provider={account.provider} size={20} />
          </div>
          <div className="min-w-0">
            <div className="flex min-w-0 items-center gap-2">
              <Card.Title className="truncate text-body leading-5">{account.name || account.id}</Card.Title>
              {regionLabel ? <span className="shrink-0 rounded-full bg-surface-secondary px-1.5 py-px text-caption text-muted" title={provider}>{regionLabel}</span> : null}
            </div>
            <div className="flex min-w-0 items-center gap-1">
              <Card.Description className="mono truncate text-caption leading-4 text-foreground/60" title={`${account.id}${account.remote_uid ? ` · UID ${account.remote_uid}` : ''}`}>
                {shortIdentity}
              </Card.Description>
              {account.proxy_url ? (
                <p className="mono truncate text-caption leading-4 text-muted" title={account.proxy_url}>
                  {t('accountProxyOverride', { proxy: account.proxy_url })}
                </p>
              ) : null}
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                className="size-5 min-w-0 shrink-0 text-muted"
                aria-label={idCopied ? t('copied') : t('copy')}
                onPress={() => {
                  void copyText(identity).then((ok) => {
                    if (!ok) return
                    setIdCopied(true)
                    window.setTimeout(() => setIdCopied(false), 1100)
                  })
                }}
              >
                <CopyIcon copied={idCopied} size={12} />
              </Button>
            </div>
          </div>
        </div>
        <div className="flex max-w-[48%] shrink-0 flex-wrap justify-end gap-1.5">
          <span ref={chipRef}>
            {modelCooldowns.length && state === 'cooling' ? (
              <Tooltip>
                <Tooltip.Trigger>
                  <span className="inline-flex cursor-help"><Chip size="sm" variant="soft" color={stateColor}>{stateCopy}</Chip></span>
                </Tooltip.Trigger>
                <Tooltip.Content>
                  <div className="space-y-1.5">
                    <div className="font-medium">{t('partialCooling')}</div>
                    {modelCooldowns.map(({ model, until, source }) => (
                      <div key={model} className="flex items-center justify-between gap-4 text-caption">
                        <span>{model} · {source === 'gateway' ? t('cooldownSourceGateway') : t('cooldownSourceUpstream')}</span>
                        <span className="mono text-foreground/65">{cooldownLabel(until)}</span>
                      </div>
                    ))}
                  </div>
                </Tooltip.Content>
              </Tooltip>
            ) : state === 'scheduled' && opensAtLabel ? (
              <Tooltip>
                <Tooltip.Trigger>
                  <span className="inline-flex cursor-help"><Chip size="sm" variant="soft" color={stateColor}>{stateCopy}</Chip></span>
                </Tooltip.Trigger>
                <Tooltip.Content>
                  <div className="space-y-1 text-caption">
                    <div className="font-medium">{t('scheduled')}</div>
                    <div>{t('scheduleOpensAt', { time: opensAtLabel })}</div>
                  </div>
                </Tooltip.Content>
              </Tooltip>
            ) : (
              <Chip size="sm" variant="soft" color={stateColor}>{stateCopy}</Chip>
            )}
          </span>
          {account.available_start && account.available_end ? (
            <Tooltip>
              <Tooltip.Trigger>
                <span className="inline-flex cursor-help">
                  <Chip size="sm" variant="soft">{account.available_start}–{account.available_end}</Chip>
                </span>
              </Tooltip.Trigger>
              <Tooltip.Content>
                <div className="space-y-1 text-caption">
                  <div className="font-medium">{t('availableWindowLabel')}</div>
                  <div>{account.available_start}–{account.available_end}</div>
                  {account.available_timezone ? <div>{t('availableTimezone')}: {account.available_timezone}</div> : <div>{t('availableTimezoneLocal')}</div>}
                  {account.available_days ? <div>{t('availableDays')}: {account.available_days}</div> : <div>{t('availableDaysEvery')}</div>}
                  {state === 'scheduled' && opensAtLabel ? <div>{t('scheduleOpensAt', { time: opensAtLabel })}</div> : null}
                </div>
              </Tooltip.Content>
            </Tooltip>
          ) : account.available_days || account.available_timezone ? (
            <Chip size="sm" variant="soft">{t('availableScheduleSet')}</Chip>
          ) : null}
          {modelCooldowns.length && state !== 'cooling' ? (
            // 点击「部分模型冷却」标签直接展开卡片底部的「冷却中的模型」区块，
            // 不用再绕「更多」菜单；再点一次收起。保留 hover Tooltip 预览。
            // 用原生 button 保证键盘可达，aria-expanded / aria-controls 关联面板。
            <Tooltip>
              <Tooltip.Trigger role="none" tabIndex={-1}>
                <button
                  type="button"
                  className="inline-flex cursor-pointer rounded-full outline-none focus-visible:ring-2 focus-visible:ring-focus focus-visible:ring-offset-2 focus-visible:ring-offset-background"
                  aria-expanded={cooldownsOpen}
                  aria-controls={cooldownsOpen ? cooldownsPanelId : undefined}
                  onClick={() => setCooldownsOpen((open) => !open)}
                >
                  <Chip size="sm" variant="soft" color="warning">{t('partialCooling')}</Chip>
                </button>
              </Tooltip.Trigger>
              <Tooltip.Content>
                <div className="space-y-1.5">
                  <div className="font-medium">{t('partialCooling')}</div>
                  {modelCooldowns.map(({ model, until, source }) => (
                    <div key={model} className="flex items-center justify-between gap-4 text-caption">
                      <span>{model} · {source === 'gateway' ? t('cooldownSourceGateway') : t('cooldownSourceUpstream')}</span>
                      <span className="mono text-foreground/65">{cooldownLabel(until)}</span>
                    </div>
                  ))}
                </div>
              </Tooltip.Content>
            </Tooltip>
          ) : null}
        </div>
      </Card.Header>

      <Card.Content className="gap-1.5 px-4 pb-3">
        <RuntimeMeter state={state} stateCopy={stateCopy} t={t} />

        {coverage ? (
          <div className="flex flex-wrap items-center gap-1.5 text-caption">
            <Chip size="sm" variant="soft" color={coverageWarning ? 'warning' : 'default'}>
              {t('coverageCatalog', { n: coverage.catalog_models || 0 })}
            </Chip>
            {coverageIssues > 0 ? (
              <Tooltip>
                <Tooltip.Trigger>
                  <span className="inline-flex cursor-help">
                    <Chip size="sm" variant="soft" color="warning">
                      {t('coverageMissingGap', { n: coverageIssues })}
                    </Chip>
                  </span>
                </Tooltip.Trigger>
                <Tooltip.Content>
                  <div className="max-w-sm space-y-1 text-caption">
                    {(coverage.missing_enabled || []).map((model) => <div key={`missing-${model}`} className="mono">{model}</div>)}
                  </div>
                </Tooltip.Content>
              </Tooltip>
            ) : null}
            {coverage.unknown_catalog ? <Chip size="sm" variant="soft" color="warning">{t('coverageUnknown')}</Chip> : null}
            {coverage.stale_catalog ? <Chip size="sm" variant="soft" color="warning">{t('coverageStale')}</Chip> : null}
            {coverage.empty_catalog ? <Chip size="sm" variant="soft" color="danger">{t('coverageEmpty')}</Chip> : null}
          </div>
        ) : null}

        {quotaHasMeter(account.quota) && account.quota ? (
          <QuotaMeter
            quota={account.quota}
            t={t}
            label={t('quota')}
            usedLabel={t('quotaUsed')}
            remainingLabel={t('quotaRemaining')}
            addOnLabel={account.provider === 'trae' ? t('quotaWorkCredits') : t('quotaAddOn')}
            resourcePackageLabel={t('quotaResourcePackage')}
            exceededLabel={t('quotaExceeded')}
            provider={account.provider}
          />
        ) : <span className="text-caption text-foreground/65">{quotaPlaceholder(state, account.provider || '', region, account.quota_supported, t)}</span>}

        {account.provider === 'kiro' && onPullOverage && onToggleOverage ? (
          <KiroOverageRow
            quota={account.quota}
            writable={overageWritable}
            pulling={busyKind === 'overage-pull'}
            switching={busyKind === 'overage-switch'}
            t={t}
            onPull={onPullOverage}
            onToggle={onToggleOverage}
          />
        ) : null}

        {lastError && errorPresentation ? (
          <Tooltip>
            <Tooltip.Trigger>
              <div className="flex w-full cursor-help gap-2 rounded-lg bg-surface-secondary p-2 text-left text-caption leading-5 text-foreground" role="status">
                <WarningCircle
                  size={14}
                  className={`mt-0.5 shrink-0 ${errorPresentation.scope === 'account' ? 'text-danger' : 'text-warning'}`}
                />
                <div className="min-w-0 flex-1">
                  <div className={`mb-0.5 truncate font-medium ${errorPresentation.scope === 'account' ? 'text-danger' : 'text-warning'}`}>
                    {errorPresentation.scope === 'account'
                      ? t('lastErrorAccount')
                      : t('lastErrorModel', { models: errorPresentation.models.join(' · ') })}
                  </div>
                  {errorKind ? <div className="mono mb-0.5 truncate text-caption opacity-75">{errorKind}</div> : null}
                  <p className="break-words line-clamp-3">{lastError}</p>
                </div>
              </div>
            </Tooltip.Trigger>
            <Tooltip.Content>
              <div className={`max-w-md whitespace-pre-wrap break-words ${errorPresentation.scope === 'account' ? 'text-danger' : 'text-warning'}`}>
                <div className="mb-1 font-medium">
                  {errorPresentation.scope === 'account'
                    ? t('lastErrorAccount')
                    : t('lastErrorModel', { models: errorPresentation.models.join(' · ') })}
                </div>
                {errorKind ? <div className="mono mb-1 text-caption opacity-75">{errorKind}</div> : null}
                <div className="text-foreground">{lastError}</div>
              </div>
            </Tooltip.Content>
          </Tooltip>
        ) : null}

        {feedback ? (
          <div className="flex w-full items-start gap-2 rounded-lg bg-surface-secondary p-2 text-caption leading-5">
            {feedback.kind === 'success' ? (
              <CheckCircle size={14} weight="fill" className="mt-0.5 shrink-0 text-success" />
            ) : feedback.kind === 'error' ? (
              <XCircle size={14} weight="fill" className="mt-0.5 shrink-0 text-danger" />
            ) : (
              <WarningCircle size={14} weight="fill" className="mt-0.5 shrink-0 text-warning" />
            )}
            <div className="min-w-0 flex-1">
              {feedback.kind === 'success' ? (
                <span className="font-medium text-success">{t('checkinRecordSuccess')}</span>
              ) : feedback.kind === 'already' ? (
                <span className="font-medium text-warning">{t('checkinRecordAlready')}</span>
              ) : feedback.kind === 'skipped' ? (
                <span className="font-medium text-warning">{t('checkinRecordSkipped')}</span>
              ) : (
                <span className="font-medium text-danger">{t('checkinRecordFailed')}</span>
              )}
              {feedback.message ? (
                <div className="mt-0.5">
                  <p className="break-words line-clamp-2 text-foreground/80">{feedback.message}</p>
                  <div className="mt-1 flex items-center gap-2">
                    <span className="text-caption text-muted">{t('checkinTruncated')}</span>
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 min-w-0 gap-1 px-1.5 text-caption"
                      onPress={() => {
                        void copyText(feedback.message || '').then((ok) => {
                          if (!ok || !feedback) return
                          setCopiedKey(feedback)
                          window.setTimeout(() => setCopiedKey(null), 1100)
                        })
                      }}
                    >
                      <CopyIcon copied={feedbackCopied} size={13} />
                      {feedbackCopied ? t('copied') : t('checkinCopyError')}
                    </Button>
                  </div>
                </div>
              ) : null}
            </div>
          </div>
        ) : null}
      </Card.Content>

      {authPanelOpen && account.enabled ? (
        <section ref={authRef} className="grid gap-3 bg-surface-secondary/55 px-3 py-3">
          <>
          {browserLogin ? (
          <div>
            <div className="text-caption font-medium text-muted">{t('oauthDeviceFlow')}</div>
            <p className="mt-1.5 text-caption leading-5 text-muted">{account.provider === 'codex' ? t('wizardCodexBrowserLead') : t('qoderLoginHint')}</p>
            <div className="mt-2.5 flex flex-wrap gap-2">
              {account.provider === 'codex' ? (
                <>
                  <Button size="sm" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('cli')}><ShieldCheck size={14} />{t('startCodexCliLogin')}</Button>
                  <Button size="sm" variant="secondary" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('chatgpt')}><ShieldCheck size={14} />{t('startCodexChatGPTLogin')}</Button>
                </>
              ) : account.provider === 'kiro' ? (
                <>
                  <Button size="sm" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('builder_id')}><ShieldCheck size={14} />{t('kiroLoginBuilder')}</Button>
                  <Button size="sm" variant="secondary" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('idc')}><ShieldCheck size={14} />{t('kiroLoginIDC')}</Button>
                  <Button size="sm" variant="secondary" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('microsoft')}><ShieldCheck size={14} />{t('kiroLoginMicrosoft')}</Button>
                  <Button size="sm" variant="secondary" isPending={busyKind === 'device'} onPress={() => onDeviceLogin('sso')}><ShieldCheck size={14} />{t('kiroLoginSSO')}</Button>
                </>
              ) : (
                <Button size="sm" isPending={busyKind === 'device'} onPress={() => onDeviceLogin()}><ShieldCheck size={14} />{t('startBrowserLogin')}</Button>
              )}
            </div>
            {(account.provider === 'trae' || account.provider === 'codex' || account.provider === 'devin' || account.provider === 'kiro' || account.provider === 'deveco') && onSubmitCallback && onCallbackChange ? (
              <div className="mt-3 space-y-2">
                <div className="space-y-1 text-caption leading-4 text-muted">
                  <p>{t(account.provider === 'deveco' ? 'devecoCallbackLead' : 'wizardCallbackLead')}</p>
                  {account.provider === 'deveco' ? (
                    // 这一步是操作者真正要做的动作，加粗成正文色，避免和上面的原因说明一起被当成可忽略的灰字。
                    <p className="font-semibold text-foreground">{t('devecoCallbackSteps')}</p>
                  ) : null}
                </div>
                <TextArea
                  className="h-24 w-full resize-none font-mono text-caption leading-5"
                  value={callbackUrl || ''}
                  onChange={(event) => onCallbackChange(event.target.value)}
                  placeholder={t(account.provider === 'deveco' ? 'devecoCallbackPh' : 'wizardCallbackPh')}
                  aria-label={t(account.provider === 'deveco' ? 'devecoCallbackPh' : 'wizardCallbackPh')}
                />
                <Button size="sm" variant="secondary" isPending={busyKind === 'callback'} onPress={onSubmitCallback}>
                  {t('wizardSubmitCallback')}
                </Button>
              </div>
            ) : null}
          </div>
          ) : null}
          {patLogin ? (
          <div>
            <div className="text-caption font-medium text-muted">{t('patFallback')}</div>
            <div className="mt-2.5 flex flex-col gap-2 sm:flex-row">
              <TextField className="flex-1" type="password" value={pat} onChange={onPatChange}>
                <Label className="sr-only">{t('pat')}</Label>
                <Input placeholder={t('pasteToken')} aria-label={t('pat')} />
              </TextField>
              <Button size="sm" variant="secondary" isPending={busyKind === 'pat'} onPress={onPatLogin}><Key size={14} />{t('usePat')}</Button>
            </div>
          </div>
          ) : null}
          {authUrl || note ? (
            <div className="text-caption">
              {authUrl ? (
                <div>
                  <div className="mb-1 text-caption font-medium text-muted">{t('authUrl')}</div>
                  <code className="mono block break-all text-foreground">{authUrl}</code>
                  <div className="mt-2 flex flex-wrap gap-2">
                    <Button size="sm" variant="secondary" onPress={() => window.open(authUrl, '_blank', 'noopener,noreferrer')}>
                      <ArrowSquareOut size={14} />{t('openAuthUrl')}
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      onPress={() => {
                        void copyText(authUrl).then((ok) => {
                          if (!ok) return
                          setAuthCopied(true)
                          window.setTimeout(() => setAuthCopied(false), 1100)
                        })
                      }}
                    >
                      <CopyIcon copied={authCopied} />
                      {authCopied ? t('copied') : t('copy')}
                    </Button>
                  </div>
                </div>
              ) : null}
              {note ? <p className="mt-1 text-muted">{note}</p> : null}
            </div>
          ) : null}
          </>
        </section>
      ) : null}

      {onCheckin ? (
        <div className="mt-auto flex items-center justify-between gap-2 px-4 pb-2.5 text-caption text-muted">
          <Tooltip>
            <Tooltip.Trigger>
              <span className="flex min-w-0 cursor-help flex-wrap items-center gap-1.5">
                <span className="font-medium text-foreground/75">{t('checkinStatus')}</span>
                <span className={checkinStatus === 'error' ? 'text-danger' : ''}>{t(checkinLabel)}</span>
                {!checkedInCurrentDay && checkinStatus === 'pending' ? (
                  <span className="whitespace-nowrap rounded-full bg-warning/15 px-1.5 py-px font-medium text-warning">
                    {t('checkinPending')}
                  </span>
                ) : null}
              </span>
            </Tooltip.Trigger>
            <Tooltip.Content>
              {account.last_checkin_at ? t('checkinServerTime', { time: formatCheckinMoment(account.last_checkin_at, checkinTimeZone) }) : t('lastCheckinNone')}
              {account.last_checkin_msg ? ` · ${account.last_checkin_msg}` : ''}
              {syncedAt ? ` · ${t('checkinUpstreamSynced', { time: syncedAt })}` : ''}
            </Tooltip.Content>
          </Tooltip>
          <Tooltip>
            <Tooltip.Trigger>
              <span className="flex shrink-0 cursor-help items-center gap-1.5 whitespace-nowrap">
                <span>{t('checkinDaily')}</span>
                <span className="mono text-caption text-foreground/55">{checkinSchedule}</span>
                <CompactSwitch isSelected={Boolean(account.auto_checkin)} isDisabled={Boolean(busyKind)} ariaLabel={t('autoCheckin')} onChange={(selected) => onToggleAutoCheckin?.(selected)} />
              </span>
            </Tooltip.Trigger>
            <Tooltip.Content>{t('checkinAutoScheduleHint', { time: checkinSchedule ?? '' })}{` · ${t('checkinServerClock', { timezone: checkinTimeZone })}`}</Tooltip.Content>
          </Tooltip>
        </div>
      ) : null}

      <Card.Footer className={`flex flex-nowrap items-center gap-1 bg-surface-secondary px-2 py-2${onCheckin ? '' : ' mt-auto'}`}>
        {onRefresh ? (
          <Tooltip>
            <Tooltip.Trigger role="none" tabIndex={-1}>
              <Button isIconOnly size="sm" variant="ghost" isPending={busyKind === 'refresh'} onPress={onRefresh} aria-label={t('refreshAccount')}>
                <ArrowClockwise size={15} />
              </Button>
            </Tooltip.Trigger>
            <Tooltip.Content>{t('refreshAccount')}</Tooltip.Content>
          </Tooltip>
        ) : null}
        <Tooltip>
          <Tooltip.Trigger role="none" tabIndex={-1}>
            <Button isIconOnly size="sm" variant={authPanelOpen ? 'secondary' : 'ghost'} isDisabled={!account.enabled} onPress={onToggleAuthPanel} aria-label={t('authentication')}>
              <Key size={15} />
            </Button>
          </Tooltip.Trigger>
          <Tooltip.Content>{t('authentication')}</Tooltip.Content>
        </Tooltip>
        <Tooltip>
          <Tooltip.Trigger role="none" tabIndex={-1}>
            <Button isIconOnly size="sm" variant="ghost" onPress={onEdit} aria-label={t('editAccount')}>
              <PencilSimple size={15} />
            </Button>
          </Tooltip.Trigger>
          <Tooltip.Content>{t('editAccount')}</Tooltip.Content>
        </Tooltip>
        {onClaimStudentCredit ? (
          <Tooltip>
            <Tooltip.Trigger role="none" tabIndex={-1}>
              <Button isIconOnly size="sm" variant="ghost" isPending={busyKind === 'student-credit'} isDisabled={!account.enabled} onPress={onClaimStudentCredit} aria-label={t('claimStudentCredit')}>
                <GraduationCap size={15} />
              </Button>
            </Tooltip.Trigger>
            <Tooltip.Content>{t('claimStudentCredit')}</Tooltip.Content>
          </Tooltip>
        ) : null}
        <Dropdown>
          <Button isIconOnly size="sm" variant={cooldownsOpen ? 'secondary' : 'ghost'} isPending={busyKind === 'checkin' || busyKind === 'clear-cooldown'} aria-label={t('more')} className="relative">
            <DotsThreeVertical size={16} />
            {modelCooldowns.length ? <span className="absolute top-1 right-1 size-1.5 rounded-full bg-warning" aria-hidden /> : null}
          </Button>
          <Dropdown.Popover placement="bottom start">
            <Dropdown.Menu
              aria-label={t('more')}
              disabledKeys={[
                ...(!account.enabled || Boolean(busyKind) ? ['checkin'] : []),
                ...(busyKind ? ['clear-cooldown'] : []),
              ]}
              onAction={(key) => {
                if (key === 'models') onViewModels()
                if (key === 'cooldowns') setCooldownsOpen((open) => !open)
                if (key === 'clear-cooldown') onClearCooldown?.()
                if (key === 'checkin') onCheckin?.()
                if (key === 'checkin-records') onViewCheckins?.()
                if (key === 'export') onExport()
                if (key === 'delete') onDelete()
              }}
            >
              <Dropdown.Item id="models" textValue={t('accountModels')}><Cube size={15} />{t('accountModels')}</Dropdown.Item>
              <Dropdown.Item id="cooldowns" textValue={t('modelCooldowns')}>
                <Timer size={15} className={modelCooldowns.length ? 'text-warning' : undefined} />
                {t('modelCooldowns')}
                {modelCooldowns.length ? <span className="mono ml-auto text-caption text-warning">{modelCooldowns.length}</span> : null}
              </Dropdown.Item>
              {onClearCooldown && hasCooldown ? (
                <Dropdown.Item id="clear-cooldown" textValue={t('clearCooldown')}>
                  <ArrowCounterClockwise size={15} />
                  {t('clearCooldown')}
                </Dropdown.Item>
              ) : null}
              {onCheckin ? <Dropdown.Item id="checkin" textValue={t('checkinNow')}><CalendarCheck size={15} />{t('checkinNow')}</Dropdown.Item> : null}
              {onViewCheckins ? <Dropdown.Item id="checkin-records" textValue={t('checkinRecords')}><ListBullets size={15} />{t('checkinRecords')}</Dropdown.Item> : null}
              {account.auth_type !== 'none' ? <Dropdown.Item id="export" textValue={t('export')}><Copy size={15} />{t('export')}</Dropdown.Item> : null}
              <Dropdown.Item id="delete" textValue={t('delete')} className="text-danger"><TrashSimple size={15} />{t('delete')}</Dropdown.Item>
            </Dropdown.Menu>
          </Dropdown.Popover>
        </Dropdown>
        <div className="ml-auto flex shrink-0 flex-nowrap items-center whitespace-nowrap">
          <CompactSwitch
            isSelected={Boolean(account.enabled)}
            isDisabled={busyKind === 'toggle'}
            ariaLabel={account.enabled ? t('disable') : t('enable')}
            label={account.enabled ? t('enabledState') : t('disabled')}
            onChange={onToggle}
          />
        </div>
      </Card.Footer>

      {cooldownsOpen ? (
        <section id={cooldownsPanelId} className="border-t border-separator bg-surface-secondary/55 px-4 py-2.5">
          <div className="mb-2 flex items-center justify-between gap-2">
            <span className="text-caption font-medium text-muted">{t('modelCooldownsTitle')}</span>
            <span className="flex items-center gap-2">
              <span className="mono text-caption text-muted">{modelCooldowns.length}</span>
              {onClearCooldown && modelCooldowns.length ? (
                <Button size="sm" variant="ghost" isDisabled={Boolean(busyKind)} onPress={() => onClearCooldown()}>
                  {t('clearAllCooldowns')}
                </Button>
              ) : null}
            </span>
          </div>
          {modelCooldowns.length ? (
            <div className="space-y-1">
              {modelCooldowns.map(({ model, until, source }) => (
                <div key={model} className="flex items-center justify-between gap-3 rounded-lg bg-surface px-2 py-1.5 text-caption">
                  <span className="mono min-w-0 truncate" title={model}>
                    {model}
                    <span className="ml-1.5 text-muted">{source === 'gateway' ? t('cooldownSourceGateway') : t('cooldownSourceUpstream')}</span>
                  </span>
                  <span className="flex shrink-0 items-center gap-1.5">
                    <span className="mono text-warning">{cooldownLabel(until)}</span>
                    {onClearCooldown ? (
                      <Tooltip>
                        <Tooltip.Trigger role="none" tabIndex={-1}>
                          <Button isIconOnly size="sm" variant="ghost" isDisabled={Boolean(busyKind)} onPress={() => onClearCooldown(model)} aria-label={t('clearModelCooldown', { model })}>
                            <ArrowCounterClockwise size={13} />
                          </Button>
                        </Tooltip.Trigger>
                        <Tooltip.Content>{t('clearModelCooldown', { model })}</Tooltip.Content>
                      </Tooltip>
                    ) : null}
                  </span>
                </div>
              ))}
            </div>
          ) : (
            <p className="text-caption text-muted">{t('modelCooldownsEmpty')}</p>
          )}
        </section>
      ) : null}
    </Card>
  )
}
