import { copyText } from '@/lib/clipboard'
import { useEffect, useMemo, useState } from 'react'
import { Button, Card, Chip, Description, Input, Label, ListBox, Modal, NumberField, Select, Tab, Tabs } from '@heroui/react'
import { useSearchParams } from 'react-router-dom'
import { ArrowClockwise } from '@phosphor-icons/react/dist/csr/ArrowClockwise'
import { ArrowCircleUp } from '@phosphor-icons/react/dist/csr/ArrowCircleUp'
import { ArrowsSplit } from '@phosphor-icons/react/dist/csr/ArrowsSplit'
import { CheckCircle } from '@phosphor-icons/react/dist/csr/CheckCircle'
import { Copy } from '@phosphor-icons/react/dist/csr/Copy'
import { Database } from '@phosphor-icons/react/dist/csr/Database'
import { ChartBar } from '@phosphor-icons/react/dist/csr/ChartBar'
import { GearSix } from '@phosphor-icons/react/dist/csr/GearSix'
import { Key } from '@phosphor-icons/react/dist/csr/Key'
import { Lightning } from '@phosphor-icons/react/dist/csr/Lightning'
import { ShieldCheck } from '@phosphor-icons/react/dist/csr/ShieldCheck'
import { SlidersHorizontal } from '@phosphor-icons/react/dist/csr/SlidersHorizontal'
import { X } from '@phosphor-icons/react/dist/csr/X'
import { fetchConsoleKey, rotateConsoleKey, type ConsoleKeyView } from '@/api/keys'
import { fetchSystemSettings, updateSystemSettings, type ReliabilitySettings, type SystemSettings } from '@/api/system'
import { useApiKey } from '@/hooks/useApiKey'
import { useOverview } from '@/hooks/useOverview'
import { PageAlert } from '@/components/ui/PageAlert'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { FormRow } from '@/components/ui/FormRow'
import { SystemPageSkeleton } from '@/components/ui/PageSkeletons'
import { useI18n } from '@/hooks/useI18n'
import { CompactSwitch } from '@/components/ui/CompactSwitch'
import { UpdateControls } from '@/components/system/UpdateControls'
import { UpdateSourceSelector } from '@/components/system/UpdateSourceSelector'
import { useSystemUpdate } from '@/hooks/useSystemUpdate'
import { VersionHistory } from '@/components/VersionHistory'
import { buildVersionHistory } from '@/lib/versionHistory'


type SettingsTab = 'general' | 'routing' | 'security' | 'updates'
const SETTINGS_TABS: readonly SettingsTab[] = ['general', 'routing', 'security', 'updates']

// Session-affinity escape reason codes emitted by the executor. Unknown codes
// fall back to the raw code so a newer backend never renders a blank label.
const ESCAPE_REASON_KEYS: Record<string, string> = {
  account_missing: 'sessionEscapeReasonAccountMissing',
  provider_mismatch: 'sessionEscapeReasonProviderMismatch',
  provider_not_allowed: 'sessionEscapeReasonProviderNotAllowed',
  model_unavailable: 'sessionEscapeReasonModelUnavailable',
  concurrency_saturated: 'sessionEscapeReasonSaturated',
  not_ready: 'sessionEscapeReasonNotReady',
  account_cooldown: 'sessionEscapeReasonAccountCooldown',
  model_cooldown: 'sessionEscapeReasonModelCooldown',
  priority_preempted: 'sessionEscapeReasonPriorityPreempted',
  upstream_failover: 'sessionEscapeReasonUpstreamFailover',
}

export function SystemPage() {
  const { t } = useI18n()
  const escapeReasonLabel = (reason?: string) => {
    if (!reason) return ''
    const key = ESCAPE_REASON_KEYS[reason]
    return key ? t(key) : reason
  }
  const [searchParams, setSearchParams] = useSearchParams()
  const tabParam = searchParams.get('tab') as SettingsTab | null
  const tab: SettingsTab = tabParam && SETTINGS_TABS.includes(tabParam) ? tabParam : 'general'
  const selectTab = (next: SettingsTab) => setSearchParams(next === 'general' ? {} : { tab: next }, { replace: true })
  const { setApiKey } = useApiKey()
  const { refresh: refreshOverview } = useOverview()
  const [consoleKey, setConsoleKey] = useState<ConsoleKeyView | null>(null)
  const [settings, setSettings] = useState<SystemSettings | null>(null)
  const [settingsLoading, setSettingsLoading] = useState(true)
  const [proxyDraft, setProxyDraft] = useState('')
  const [settingsBusy, setSettingsBusy] = useState(false)
  const [consoleBusy, setConsoleBusy] = useState(false)
  const [rotateOpen, setRotateOpen] = useState(false)
  const [rotatedSecret, setRotatedSecret] = useState('')
  const [copied, setCopied] = useState(false)
  const [restoreTarget, setRestoreTarget] = useState('')
  const update = useSystemUpdate()
  const { info, loading, checking, submitting, error, setError, load, canRollback, rollbackTo } = update
  const historyReleases = useMemo(
    () => buildVersionHistory(info?.current_version || '', info?.next_version, info?.release, info?.recent_releases, info?.rollback_versions),
    [info?.current_version, info?.next_version, info?.release, info?.recent_releases, info?.rollback_versions],
  )
  const rollbackTags = useMemo(() => (info?.rollback_versions || []).map((release) => release.tag_name), [info?.rollback_versions])


  useEffect(() => {
    let active = true
    const timer = window.setTimeout(() => {
      void fetchConsoleKey().then((result) => { if (active) setConsoleKey(result) }).catch(() => undefined)
      void fetchSystemSettings().then((result) => {
        if (!active) return
        setSettings(result)
        setProxyDraft(result.proxy_url || '')
      }).catch((err) => {
        if (active) setError(err instanceof Error ? err.message : String(err))
      }).finally(() => {
        if (active) setSettingsLoading(false)
      })
    }, 0)
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [setError])


  async function updateCrossProviderModelPool(enabled: boolean) {
    const previous = settings?.cross_provider_model_pool ?? true
    setSettings((current) => current ? { ...current, cross_provider_model_pool: enabled } : current)
    setSettingsBusy(true)
    setError('')
    try {
      setSettings(await updateSystemSettings({ cross_provider_model_pool: enabled }))
      // The sidebar entry and the route guard read this flag from the overview
      // summary; refresh it so toggling the switch takes effect immediately.
      void refreshOverview(undefined, { silent: true }).catch(() => undefined)
    } catch (err) {
      setSettings((current) => current ? { ...current, cross_provider_model_pool: previous } : current)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  async function updateCheckinDisabledAccounts(enabled: boolean) {
    const previous = settings?.checkin_disabled_accounts ?? false
    setSettings((current) => current ? { ...current, checkin_disabled_accounts: enabled } : current)
    setSettingsBusy(true)
    setError('')
    try {
      setSettings(await updateSystemSettings({ checkin_disabled_accounts: enabled }))
    } catch (err) {
      setSettings((current) => current ? { ...current, checkin_disabled_accounts: previous } : current)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  async function updateProxyURL(value: string) {
    const saved = settings?.proxy_url || ''
    // Nothing changed in the field: keep the draft as-is and skip the PATCH so
    // a no-op blur never reloads workers.
    if (value === saved) {
      setProxyDraft(saved)
      return
    }
    const previousDraft = proxyDraft
    setProxyDraft(value)
    setSettings((current) => current ? { ...current, proxy_url: value } : current)
    setSettingsBusy(true)
    setError('')
    try {
      const updated = await updateSystemSettings({ proxy_url: value })
      setSettings(updated)
      setProxyDraft(updated.proxy_url || '')
    } catch (err) {
      setProxyDraft(previousDraft)
      setSettings((current) => current ? { ...current, proxy_url: saved } : current)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  async function updateRoutingStrategy(strategy: SystemSettings['routing_strategy']) {
    const previous = settings?.routing_strategy || 'weighted-round-robin'
    setSettings((current) => current ? { ...current, routing_strategy: strategy } : current)
    setSettingsBusy(true)
    setError('')
    try {
      setSettings(await updateSystemSettings({ routing_strategy: strategy }))
    } catch (err) {
      setSettings((current) => current ? { ...current, routing_strategy: previous } : current)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  async function updateReliability(patch: (current: ReliabilitySettings) => ReliabilitySettings) {
    const previous = settings?.reliability
    if (!previous) return
    const next = patch(previous)
    setSettings((current) => current ? { ...current, reliability: next } : current)
    setSettingsBusy(true)
    setError('')
    try {
      setSettings(await updateSystemSettings({ reliability: next }))
    } catch (err) {
      setSettings((current) => current ? { ...current, reliability: previous } : current)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSettingsBusy(false)
    }
  }

  function reliabilityNumber(
    label: string,
    value: number,
    onCommit: (n: number) => void,
    opts?: { min?: number; max?: number; hint?: string },
  ) {
    return (
      <FormRow label={label} hint={opts?.hint}>
        <NumberField
          value={value}
          onChange={(next) => {
            if (next == null || !Number.isFinite(next)) return
            onCommit(Math.round(next))
          }}
          minValue={opts?.min ?? 0}
          maxValue={opts?.max ?? 256}
          isDisabled={settingsBusy || !settings?.reliability}
        >
          <NumberField.Group className="w-full">
            <NumberField.DecrementButton />
            <NumberField.Input aria-label={label} />
            <NumberField.IncrementButton />
          </NumberField.Group>
        </NumberField>
      </FormRow>
    )
  }

  if ((loading && !info) || (settingsLoading && !settings)) return <SystemPageSkeleton />

  return (
    <div className="space-y-6">
      <section className="flex flex-wrap items-center justify-end gap-4 pb-4">
        <Button size="sm" variant="secondary" isPending={checking} onPress={() => void load(true)}>
          <ArrowClockwise size={15} />{t('checkUpdates')}
        </Button>
      </section>

      {error ? <PageAlert title={error} /> : null}

      <Tabs selectedKey={tab} onSelectionChange={(key) => selectTab(String(key) as SettingsTab)}>
        <Tabs.ListContainer className="w-fit max-w-full overflow-x-auto">
          <Tabs.List aria-label={t('systemSettingsTitle')}>
            <Tab id="general" className="gap-1.5 whitespace-nowrap">
              <GearSix size={13} />{t('settingsTabGeneral')}
            </Tab>
            <Tab id="routing" className="gap-1.5 whitespace-nowrap">
              <ArrowsSplit size={13} />{t('settingsTabRouting')}
            </Tab>
            <Tab id="security" className="gap-1.5 whitespace-nowrap">
              <ShieldCheck size={13} />{t('settingsTabSecurity')}
            </Tab>
            <Tab id="updates" className="gap-1.5 whitespace-nowrap">
              <ArrowCircleUp size={13} />{t('settingsTabUpdates')}
            </Tab>
          </Tabs.List>
        </Tabs.ListContainer>
        <Tabs.Panel id="general" className="pt-5">
          <div className="grid gap-5 xl:grid-cols-2 items-start">
          <Card data-gsap-reveal>
            <div className="flex items-start gap-3">
              <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><SlidersHorizontal size={15} /></div>
              <div>
                <h3 className="font-semibold">{t('proxySettingsTitle')}</h3>
                <p className="mt-1 text-caption leading-5 text-muted">{t('proxySettingsHint')}</p>
              </div>
            </div>
            <div className="mt-4 space-y-1.5">
              <Label className="text-body font-medium text-muted">{t('proxyUrl')}</Label>
              <Input
                value={proxyDraft}
                onChange={(event) => setProxyDraft(event.target.value)}
                onBlur={(event) => void updateProxyURL(event.target.value.trim())}
                placeholder={t('systemProxyUrlPlaceholder')}
                disabled={settingsBusy || !settings}
              />
              <Description className="text-caption leading-5 text-muted">{t('proxyUrlHint')}</Description>
            </div>
          </Card>
          <Card data-gsap-reveal>
            <div className="flex items-start justify-between gap-4">
              <div className="flex items-start gap-3">
                <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><CheckCircle size={15} /></div>
                <div>
                  <h3 className="font-semibold">{t('checkinDisabledAccountsTitle')}</h3>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('checkinDisabledAccountsHint')}</p>
                </div>
              </div>
              <CompactSwitch
                isSelected={settings?.checkin_disabled_accounts ?? false}
                isDisabled={settingsBusy || !settings}
                ariaLabel={t('checkinDisabledAccountsAriaLabel')}
                onChange={(selected) => void updateCheckinDisabledAccounts(selected)}
              />
            </div>
            <div className="mt-4 flex items-center justify-between pt-3 text-caption text-muted">
              <span>{t('checkinDisabledAccountsStatus')}</span>
              <span className="font-medium text-foreground">{settings?.checkin_disabled_accounts ? t('enabled') : t('disabled')}</span>
            </div>
          </Card>
          </div>
        </Tabs.Panel>
        <Tabs.Panel id="routing" className="pt-5">
          <div className="grid gap-5 xl:grid-cols-2 items-start">
          <Card data-gsap-reveal>
            <div className="flex items-start gap-3">
              <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><SlidersHorizontal size={15} /></div>
              <div>
                <h3 className="font-semibold">{t('routingStrategyTitle')}</h3>
                <p className="mt-1 text-caption leading-5 text-muted">{t('routingStrategyHint')}</p>
              </div>
            </div>
            <div className="mt-4 pt-4">
              <FormRow label={t('routingStrategy')}>
                <Select
                  fullWidth
                  aria-label={t('routingStrategy')}
                  value={settings?.routing_strategy || 'weighted-round-robin'}
                  isDisabled={settingsBusy || !settings}
                  onChange={(value) => {
                    if (typeof value === 'string' && value) void updateRoutingStrategy(value as SystemSettings['routing_strategy'])
                  }}
                >
                  <Select.Trigger className="items-center">
                    <Select.Value className="min-w-0 truncate" />
                    <Select.Indicator />
                  </Select.Trigger>
                  <Select.Popover>
                    <ListBox>
                      <ListBox.Item id="weighted-round-robin" textValue="weighted-round-robin"><Label>{t('routingBalanced')}</Label><ListBox.ItemIndicator /></ListBox.Item>
                      <ListBox.Item id="adaptive" textValue="adaptive"><Label>{t('routingAdaptive')}</Label><ListBox.ItemIndicator /></ListBox.Item>
                      <ListBox.Item id="least-busy" textValue="least-busy"><Label>{t('routingLeastBusy')}</Label><ListBox.ItemIndicator /></ListBox.Item>
                      <ListBox.Item id="fill-first" textValue="fill-first"><Label>{t('routingPrimary')}</Label><ListBox.ItemIndicator /></ListBox.Item>
                      <ListBox.Item id="fefo" textValue="fefo"><Label>{t('routingFEFO')}</Label><ListBox.ItemIndicator /></ListBox.Item>
                    </ListBox>
                  </Select.Popover>
                </Select>
              </FormRow>
            </div>
            <div className="mt-4 grid grid-cols-2 gap-2 pt-3 text-caption text-muted sm:grid-cols-4">
              <div><span className="mono block text-body font-medium text-foreground">{settings?.session_affinity?.ttl_seconds ? `${Math.round(settings.session_affinity.ttl_seconds / 60)}m` : '—'}</span>{t('sessionAffinityTTL')}</div>
              <div><span className="mono block text-body font-medium text-foreground">{settings?.session_affinity?.hits ?? 0}</span>{t('sessionAffinityHits')}</div>
              <div><span className="mono block text-body font-medium text-foreground">{settings?.session_affinity?.misses ?? 0}</span>{t('sessionAffinityMisses')}</div>
              <div><span className="mono block text-body font-medium text-foreground">{settings?.session_affinity?.escapes ?? 0}</span>{t('sessionAffinityEscapes')}</div>
            </div>
            {settings?.session_affinity?.last_escape_reason ? <Description className="mt-3 text-caption">{t('lastSessionEscape')}: {escapeReasonLabel(settings.session_affinity.last_escape_reason)}</Description> : null}
            {settings?.session_affinity?.last_miss_reason ? <Description className="mt-1 text-caption">{t('lastSessionMiss')}: {settings.session_affinity.last_miss_reason}</Description> : null}
          </Card>
          <Card data-gsap-reveal>
            <div className="flex items-start justify-between gap-4">
              <div className="flex items-start gap-3">
                <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><SlidersHorizontal size={15} /></div>
                <div>
                  <h3 className="font-semibold">{t('crossProviderModelPoolTitle')}</h3>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('crossProviderModelPoolHint')}</p>
                </div>
              </div>
              <CompactSwitch
                isSelected={settings?.cross_provider_model_pool ?? true}
                isDisabled={settingsBusy || !settings}
                ariaLabel={t('crossProviderModelPoolAriaLabel')}
                onChange={(selected) => void updateCrossProviderModelPool(selected)}
              />
            </div>
            <div className="mt-4 flex items-center justify-between pt-3 text-caption text-muted">
              <span>{t('crossProviderModelPoolStatus')}</span>
              <span className="font-medium text-foreground">{settings?.cross_provider_model_pool ? t('enabled') : t('disabled')}</span>
            </div>
          </Card>
          <Card data-gsap-reveal className="xl:col-span-2">
            <div className="flex items-start gap-3">
              <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><Lightning size={15} /></div>
              <div>
                <h3 className="font-semibold">{t('reliabilityTitle')}</h3>
                <p className="mt-1 text-caption leading-5 text-muted">{t('reliabilityHint')}</p>
              </div>
            </div>
            {settings?.reliability ? (
              <div className="mt-4 space-y-5">
                <div>
                  <h4 className="text-body font-medium">{t('reliabilityCircuitTitle')}</h4>
                  <p className="mt-1 text-caption text-muted">{t('reliabilityCircuitHint')}</p>
                  <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                    {reliabilityNumber(t('reliabilityRateLimit'), settings.reliability.circuit.rate_limit, (n) => void updateReliability((r) => ({ ...r, circuit: { ...r.circuit, rate_limit: n } })), { max: 32 })}
                    {reliabilityNumber(t('reliabilityUnavailable'), settings.reliability.circuit.unavailable, (n) => void updateReliability((r) => ({ ...r, circuit: { ...r.circuit, unavailable: n } })), { max: 32 })}
                    {reliabilityNumber(t('reliabilityAuth'), settings.reliability.circuit.auth, (n) => void updateReliability((r) => ({ ...r, circuit: { ...r.circuit, auth: n } })), { max: 32 })}
                    {reliabilityNumber(t('reliabilityQuota'), settings.reliability.circuit.quota, (n) => void updateReliability((r) => ({ ...r, circuit: { ...r.circuit, quota: n } })), { max: 32 })}
                    {reliabilityNumber(t('reliabilityWindow'), settings.reliability.circuit.window_seconds, (n) => void updateReliability((r) => ({ ...r, circuit: { ...r.circuit, window_seconds: n } })), { min: 1, max: 86400, hint: t('reliabilityWindowHint') })}
                  </div>
                </div>
                <div>
                  <h4 className="text-body font-medium">{t('reliabilityRetryTitle')}</h4>
                  <p className="mt-1 text-caption text-muted">{t('reliabilityRetryHint')}</p>
                  <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                    {reliabilityNumber(t('reliabilityRetryTimeout'), settings.reliability.retry.timeout, (n) => void updateReliability((r) => ({ ...r, retry: { ...r.retry, timeout: n } })))}
                    {reliabilityNumber(t('reliabilityRetryUnavailable'), settings.reliability.retry.unavailable, (n) => void updateReliability((r) => ({ ...r, retry: { ...r.retry, unavailable: n } })))}
                    {reliabilityNumber(t('reliabilityRetryAuth'), settings.reliability.retry.auth, (n) => void updateReliability((r) => ({ ...r, retry: { ...r.retry, auth: n } })))}
                    {reliabilityNumber(t('reliabilityRetryQuota'), settings.reliability.retry.quota, (n) => void updateReliability((r) => ({ ...r, retry: { ...r.retry, quota: n } })))}
                    {reliabilityNumber(t('reliabilityWallClock'), settings.reliability.wall_clock_seconds, (n) => void updateReliability((r) => ({ ...r, wall_clock_seconds: n })), { max: 3600, hint: t('reliabilityWallClockHint') })}
                  </div>
                </div>
              </div>
            ) : (
              <p className="mt-4 text-caption text-muted">—</p>
            )}
          </Card>
          <Card data-gsap-reveal className="xl:col-span-2">
            <div className="flex items-start justify-between gap-4">
              <div className="flex items-start gap-3">
                <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><ChartBar size={15} /></div>
                <div>
                  <h3 className="font-semibold">{t('routingHealthTitle')}</h3>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('routingHealthHint')}</p>
                </div>
              </div>
              <Button size="sm" variant="ghost" isDisabled={settingsBusy} onPress={() => {
                void fetchSystemSettings().then((result) => {
                  setSettings(result)
                  setProxyDraft(result.proxy_url || '')
                }).catch((err) => setError(err instanceof Error ? err.message : String(err)))
              }}>
                <ArrowClockwise size={14} />{t('refresh')}
              </Button>
            </div>
            <div className="mt-4 grid gap-3 sm:grid-cols-3 text-caption text-muted">
              <div>
                <span className="mono block text-body font-medium text-foreground">{settings?.routing_health?.adaptive?.length ?? 0}</span>
                {t('routingHealthAdaptiveSamples')}
              </div>
              <div>
                <span className="mono block text-body font-medium text-foreground">{settings?.routing_health?.circuits?.length ?? 0}</span>
                {t('routingHealthOpenCircuits')}
              </div>
              <div>
                <span className="mono block text-body font-medium text-foreground">
                  {settings?.reliability?.wall_clock_seconds
                    ? `${settings.reliability.wall_clock_seconds}s`
                    : t('reliabilityWallClockAuto')}
                </span>
                {t('reliabilityWallClock')}
              </div>
            </div>
            {(settings?.routing_health?.adaptive?.length ?? 0) > 0 ? (
              <div className="mt-4 overflow-x-auto rounded-lg bg-surface-secondary">
                <table className="w-full min-w-[28rem] text-left text-caption">
                  <thead className="text-muted">
                    <tr>
                      <th className="px-3 py-2 font-medium">{t('routingHealthKey')}</th>
                      <th className="px-3 py-2 font-medium">{t('routingHealthErrorEMA')}</th>
                      <th className="px-3 py-2 font-medium">{t('routingHealthLatencyEMA')}</th>
                      <th className="px-3 py-2 font-medium">{t('routingHealthSamples')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {[...(settings?.routing_health?.adaptive || [])]
                      .sort((a, b) => b.error_ema - a.error_ema)
                      .slice(0, 12)
                      .map((row) => (
                        <tr key={row.key} className="border-t border-separator">
                          <td className="mono px-3 py-1.5 text-foreground">{row.key}</td>
                          <td className="mono px-3 py-1.5">{row.error_ema.toFixed(3)}</td>
                          <td className="mono px-3 py-1.5">{Math.round(row.latency_ema_ms)}ms</td>
                          <td className="mono px-3 py-1.5">{row.samples}</td>
                        </tr>
                      ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <p className="mt-4 text-caption text-muted">{t('routingHealthEmpty')}</p>
            )}
            {(settings?.routing_health?.circuits?.length ?? 0) > 0 ? (
              <div className="mt-3 flex flex-wrap gap-2">
                {(settings?.routing_health?.circuits || []).slice(0, 16).map((row) => (
                  <Chip key={row.key} size="sm" variant="soft" color="warning">
                    <span className="mono">{row.key}</span>
                    <span className="ml-1.5">×{row.count}</span>
                  </Chip>
                ))}
              </div>
            ) : null}
          </Card>
          </div>
        </Tabs.Panel>
        <Tabs.Panel id="security" className="pt-5">
          <div className="grid gap-5 xl:grid-cols-2 items-start">
          <Card data-gsap-reveal>
            <div className="flex items-start justify-between gap-4">
              <div className="flex items-start gap-3">
                <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><Key size={15} /></div>
                <div>
                  <h3 className="font-semibold">{t('consoleKeyTitle')}</h3>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('consoleKeyHint')}</p>
                </div>
              </div>
            </div>
            <code className="mono mt-4 block rounded-lg bg-surface-secondary px-3 py-2 text-caption text-muted">{consoleKey?.prefix || '—'}</code>
            <p className="mt-3 text-caption leading-5 text-muted">{t('consoleKeyLead')}</p>
            <div className="mt-4 flex justify-end">
              <Button size="sm" variant="ghost" isPending={consoleBusy} onPress={() => setRotateOpen(true)}>{t('consoleKeyRotate')}</Button>
            </div>
          </Card>
          <Card data-gsap-reveal>
            <div className="flex items-start justify-between gap-4">
              <div className="flex items-start gap-3">
                <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface-secondary text-foreground"><Database size={15} /></div>
                <div>
                  <h3 className="font-semibold">{t('sqliteProtection')}</h3>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('sqliteProtectionHint')}</p>
                </div>
              </div>
              <ShieldCheck size={18} className="text-success" />
            </div>
            <div className="mono mt-4 rounded-lg bg-surface-secondary px-3 py-2 text-caption text-muted">/data</div>
            <div className="mt-3 grid gap-2 text-caption text-muted">
              <div className="flex items-center gap-2"><CheckCircle size={14} className="text-muted" />{t('sqliteBackupBeforeUpdate')}</div>
              <div className="flex items-center gap-2"><CheckCircle size={14} className="text-muted" />{t('sqliteKeepFive')}</div>
              <div className="flex items-center gap-2"><CheckCircle size={14} className="text-muted" />{t('sqliteRollbackTogether')}</div>
            </div>
          </Card>
          </div>
        </Tabs.Panel>
        <Tabs.Panel id="updates" className="pt-5">
          <div className="grid gap-5">
        <Card data-gsap-reveal className="overflow-hidden p-0">
          <div className="flex items-center justify-between gap-3 border-b border-separator px-5 py-4">
            <div>
              <h3 className="font-semibold">{t('versionUpdate')}</h3>
              <p className="mt-0.5 text-caption text-muted">{t('latestVersionHint')}</p>
            </div>
            <Chip size="sm" variant="soft" color={info?.has_update ? 'warning' : 'success'}>
              {info?.has_update ? (info.same_version ? t('fixedVersionBuildAvailable') : t('updateAvailable')) : t('upToDate')}
            </Chip>
          </div>

          <UpdateSourceSelector update={update} />
          <div className="px-5 py-5">
            <UpdateControls update={update} />
            <VersionHistory
              releases={historyReleases}
              currentVersion={info?.current_version || ''}
              nextVersion={info?.next_version}
              rollbackTags={rollbackTags}
              canRollback={canRollback}
              submitting={submitting}
              onRestore={setRestoreTarget}
            />
          </div>
        </Card>
          </div>
        </Tabs.Panel>
      </Tabs>

      <ConfirmDialog
        isOpen={Boolean(restoreTarget)}
        title={t('restoreVersionTitle', { version: restoreTarget })}
        description={t('restoreVersionHint')}
        confirmLabel={t('restoreThisVersion')}
        cancelLabel={t('cancel')}
        closeLabel={t('close')}
        isPending={submitting}
        status="warning"
        confirmVariant="primary"
        onClose={() => { if (!submitting) setRestoreTarget('') }}
        onConfirm={() => {
          const version = restoreTarget
          setRestoreTarget('')
          void rollbackTo(version)
        }}
      />

      <Modal.Root isOpen={rotateOpen} onOpenChange={(open: boolean) => { if (!open && !consoleBusy) setRotateOpen(false) }}>
        <Modal.Backdrop variant="blur" isDismissable={!consoleBusy}>
          <Modal.Container placement="center" size="sm">
            <Modal.Dialog>
              <Modal.Header className="items-start justify-between gap-4">
                <div>
                  <Modal.Heading className="text-section font-semibold">{t('consoleKeyRotate')}</Modal.Heading>
                  <p className="mt-1 text-caption leading-5 text-muted">{t('consoleKeyRotateHint')}</p>
                </div>
                <Modal.CloseTrigger isDisabled={consoleBusy} aria-label={t('close')} className="grid size-8 place-items-center rounded-lg text-muted hover:bg-surface-secondary"><X size={16} /></Modal.CloseTrigger>
              </Modal.Header>
              <Modal.Footer className="justify-end">
                <Button variant="ghost" isDisabled={consoleBusy} onPress={() => setRotateOpen(false)}>{t('cancel')}</Button>
                <Button variant="danger" isPending={consoleBusy} onPress={() => {
                  setConsoleBusy(true)
                  void rotateConsoleKey().then((result) => {
                    setConsoleKey(result)
                    setRotatedSecret(result.secret || '')
                    if (result.secret) setApiKey(result.secret)
                    setRotateOpen(false)
                  }).catch((err) => {
                    setError(err instanceof Error ? err.message : String(err))
                  }).finally(() => setConsoleBusy(false))
                }}>{t('consoleKeyRotateNow')}</Button>
              </Modal.Footer>
            </Modal.Dialog>
          </Modal.Container>
        </Modal.Backdrop>
      </Modal.Root>

      <Modal.Root isOpen={Boolean(rotatedSecret)} onOpenChange={(open: boolean) => { if (!open) setRotatedSecret('') }}>
        <Modal.Backdrop variant="blur">
          <Modal.Container placement="center" size="lg">
            <Modal.Dialog>
              <Modal.Header className="items-start justify-between gap-4 px-6 pt-6">
                <div>
                  <Modal.Heading className="text-section font-semibold">{t('consoleKeySecretTitle')}</Modal.Heading>
                  <p className="mt-1.5 text-body leading-6 text-muted">{t('consoleKeySecretHint')}</p>
                </div>
                <Modal.CloseTrigger aria-label={t('close')} className="grid size-9 place-items-center rounded-lg text-muted hover:bg-surface-secondary"><X size={18} /></Modal.CloseTrigger>
              </Modal.Header>
              <Modal.Body className="px-6 pb-2">
                <code className="mono block break-all rounded-lg bg-surface-secondary px-3 py-3 text-body">{rotatedSecret}</code>
              </Modal.Body>
              <Modal.Footer className="justify-end">
                <Button variant="ghost" onPress={() => setRotatedSecret('')}>{t('close')}</Button>
                <Button onPress={() => {
                  void copyText(rotatedSecret)
                  setCopied(true)
                  window.setTimeout(() => setCopied(false), 1200)
                }}>
                  <Copy size={14} />{copied ? t('copied') : t('copy')}
                </Button>
              </Modal.Footer>
            </Modal.Dialog>
          </Modal.Container>
        </Modal.Backdrop>
      </Modal.Root>

    </div>
  )
}
