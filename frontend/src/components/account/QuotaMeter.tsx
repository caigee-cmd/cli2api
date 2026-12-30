import { useRef, useState } from 'react'
import { useFillReveal } from '@/hooks/useFillReveal'
import { Button, Meter, Tooltip } from '@heroui/react'
import { CaretDown } from '@phosphor-icons/react/dist/csr/CaretDown'
import { CaretUp } from '@phosphor-icons/react/dist/csr/CaretUp'
import type { AccountQuota, AccountQuotaWindow } from '@/api/types'
import {
  codexPlanLabel,
  formatQuotaAmount,
  formatQuotaAmountExact,
  quotaExpiryLabel,
  quotaResetLabel,
  quotaTone,
  quotaUsedRatio,
  quotaWindowLabel,
  quotaWindows,
} from '@/lib/account'

const COLLAPSED_WINDOW_COUNT = 4

type Translate = (key: string, vars?: Record<string, string | number>) => string

type Props = {
  quota: AccountQuota
  t: Translate
  label: string
  usedLabel: string
  remainingLabel: string
  addOnLabel: string
  resourcePackageLabel: string
  exceededLabel: string
  provider?: string
}

function extraQuotaLines(quota: AccountQuota, remainingLabel: string, addOnLabel: string, resourcePackageLabel: string, t: Translate, provider?: string) {
  const addOn = quota.has_add_on && quota.add_on_available !== false
    ? `${addOnLabel} ${formatQuotaAmount(quota.add_on_used)} / ${formatQuotaAmount(quota.add_on_total)} ${quota.add_on_unit || 'credits'}`
    : ''
  const resourcePackage = quota.has_resource_package && quota.resource_package_available !== false
    ? `${resourcePackageLabel} ${remainingLabel} ${formatQuotaAmount(quota.resource_package_remaining)} ${quota.resource_package_unit || 'credits'}`
    : ''
	  // Package expiry is shown for providers that report real pack deadlines.
	  // A stale snapshot from another provider must not grow an expiry line.
	  const expiry = provider === 'workbuddy' || provider === 'qwenwork' ? quotaExpiryLabel(quota, t) : ''
  return [addOn, resourcePackage, expiry].filter(Boolean)
}

// windowAmountLine renders "Remaining 450 · Used 50 / 500 credits" for a
// window that reports absolute amounts. Returns '' when it has no total.
	function windowAmountLine(window: AccountQuotaWindow, usedLabel: string, remainingLabel: string) {
	  const total = window.total ?? 0
	  const remaining = window.remaining ?? 0
	  const unit = window.unit || 'credits'
	  if (!Number.isFinite(total) || total <= 0) {
	    if (!Number.isFinite(remaining) || remaining <= 0) return ''
	    return `${remainingLabel} ${formatQuotaAmountExact(remaining)} ${unit}`
	  }
	  const used = window.used ?? 0
	  const left = window.remaining ?? Math.max(0, total - used)
	  return `${remainingLabel} ${formatQuotaAmountExact(left)} · ${usedLabel} ${formatQuotaAmountExact(used)} / ${formatQuotaAmountExact(total)} ${unit}`
	}

function WindowMeter({
  window,
  t,
  extra,
  amountLine,
  resetAt,
}: {
  window: AccountQuotaWindow
  t: Translate
  extra?: string[]
  amountLine?: string
  resetAt?: string
}) {
	  const percent = Math.round(window.percentage ?? 0)
	  const label = quotaWindowLabel(window, t)
	  const usedText = t('quotaUsedPercent', { n: percent })
	  const reset = quotaResetLabel(resetAt, t)
	  const balanceOnly = (window.total ?? 0) <= 0 && (window.used ?? 0) <= 0 && (window.percentage ?? 0) <= 0
	  const valueLabel = `${label}${balanceOnly ? '' : ` · ${usedText}`}${amountLine ? ` · ${amountLine}` : ''}${reset ? ` · ${reset}` : ''}`
	  const ratio = quotaUsedRatio(window)
	  const tone = quotaTone(window)
	  const color = tone === 'danger' ? 'danger' : tone === 'warn' ? 'warning' : 'success'

	  return (
	    <Tooltip>
	      <Tooltip.Trigger className="block w-full min-w-0">
	        <div className="w-full min-w-0 cursor-help">
	          <Meter
	            render={(props) => <div {...props} role="meter" />}
	            className="account-meter account-meter--window w-full"
	            color={color}
	            size="md"
	            minValue={0}
	            maxValue={100}
	            value={balanceOnly ? 0 : Math.round(ratio * 100)}
	            aria-label={label}
	            valueLabel={valueLabel}
	          >
	            <Meter.Output className="flex w-full items-baseline justify-between gap-3 text-caption">
	              <span className="min-w-0 truncate font-medium text-foreground">{label}</span>
	              <span className="mono shrink-0 text-foreground/70">{balanceOnly ? amountLine || usedText : usedText}</span>
	            </Meter.Output>
	            {balanceOnly ? null : (
	              <Meter.Track>
	                <Meter.Fill />
	              </Meter.Track>
	            )}
	          </Meter>
	          {!balanceOnly && amountLine ? <div className="mono mt-1 truncate text-caption leading-4 text-foreground/70 tabular-nums">{amountLine}</div> : null}
	          {reset ? <div className="mt-1 text-caption leading-4 text-muted">{reset}</div> : null}
        </div>
      </Tooltip.Trigger>
      <Tooltip.Content>
        <div className="space-y-0.5">
          <div>{valueLabel}</div>
          {extra?.map((line) => <div key={line}>{line}</div>)}
        </div>
      </Tooltip.Content>
    </Tooltip>
  )
}

// Trae-style quota block: the remaining count is the headline number; the
// used / total pair plus unit sits underneath as a secondary mono line.
// Devin daily / weekly / monthly windows each occupy a full-width row with
// a titled bar, used percent, and reset copy.
export function QuotaMeter({ quota, t, label, usedLabel, remainingLabel, addOnLabel, resourcePackageLabel, exceededLabel, provider }: Props) {
  const unit = quota.unit || 'credits'
  const used = `${formatQuotaAmount(quota.used)} / ${formatQuotaAmount(quota.total)}`
  const remaining = `${formatQuotaAmount(quota.remaining)}`
  const extra = extraQuotaLines(quota, remainingLabel, addOnLabel, resourcePackageLabel, t, provider)
  const windows = quotaWindows(quota)
  const isCodeArts = provider === 'codearts'
  // Older snapshots copied the same calendar date onto every CodeArts window.
  const periodEndDate = quota.period_end_date || (isCodeArts
    ? windows.find(w => /^\d{4}-\d{2}-\d{2}$/.test(w.reset_at ?? ''))?.reset_at
    : undefined)
  const [showAllWindows, setShowAllWindows] = useState(false)
  const visibleWindows = showAllWindows ? windows : windows.slice(0, COLLAPSED_WINDOW_COUNT)
  const hiddenWindowCount = Math.max(0, windows.length - COLLAPSED_WINDOW_COUNT)
  const plan = provider === 'codex' || provider === 'kiro' ? codexPlanLabel(quota.plan) : ''
  const ratio = quotaUsedRatio(quota)
  const tone = quotaTone(quota)
  const color = tone === 'danger' ? 'danger' : tone === 'warn' ? 'warning' : 'success'
  const rootRef = useRef<HTMLDivElement>(null)
  useFillReveal(rootRef)
  if (provider === 'custom') {
    return (
      <div className="flex items-baseline gap-2 text-caption">
        <span className="text-muted">{t('customBalance')}</span>
        <span className="text-body font-semibold tabular-nums text-foreground">{formatQuotaAmount(quota.remaining)}</span>
      </div>
    )
  }
  const balanceOnly = (quota.total ?? 0) <= 0 && (quota.used ?? 0) <= 0 && (quota.percentage ?? 0) <= 0 && !quota.exceeded
  const valueLabel = balanceOnly
    ? `${remainingLabel} ${remaining} ${unit}${extra.length ? ` · ${extra.join(' · ')}` : ''}`
    : `${usedLabel} ${used} ${unit} · ${remainingLabel} ${remaining} ${unit}${extra.length ? ` · ${extra.join(' · ')}` : ''}`

  if (windows.length > 0) {
    return (
      <div ref={rootRef} className="account-quota-windows flex w-full min-w-0 flex-col gap-3">
        {isCodeArts && (periodEndDate || quota.expiring_soon_credits != null) && (
          <div className="text-caption text-muted">
            {periodEndDate && <div>{t('quotaPeriodEndDate', { date: periodEndDate })}</div>}
            {quota.expiring_soon_credits != null && (
              <div className="tabular-nums">{t('quotaExpiringSoonCredits', { amount: quota.expiring_soon_credits })}</div>
            )}
          </div>
        )}
        {plan ? (
          <div className="flex items-center justify-between gap-3 text-caption">
            <span className="text-muted">{t('quotaPlan')}</span>
            <span className="font-medium text-foreground">{plan}</span>
          </div>
        ) : null}
        {visibleWindows.map((window, index) => (
          <div key={window.id || String(index)} className="w-full min-w-0">
            <WindowMeter
              window={window}
              t={t}
              resetAt={isCodeArts ? undefined : window.reset_at}
              extra={index === 0 ? extra : undefined}
	              amountLine={provider === 'kiro' || provider === 'qwenwork' || provider === 'deveco' ? windowAmountLine(window, usedLabel, remainingLabel) : undefined}
            />
          </div>
        ))}
        {hiddenWindowCount > 0 ? (
          <Button
            size="sm"
            variant="ghost"
            className="mx-auto -my-1 min-w-0 px-2 text-caption text-muted"
            aria-expanded={showAllWindows}
            onPress={() => setShowAllWindows((current) => !current)}
          >
            {showAllWindows ? <CaretUp size={13} /> : <CaretDown size={13} />}
            {t(showAllWindows ? 'quotaWindowsCollapse' : 'quotaWindowsExpand', { count: hiddenWindowCount })}
          </Button>
        ) : null}
      </div>
    )
  }

  return (
    <Tooltip>
      <Tooltip.Trigger>
        <div ref={rootRef} className="w-full cursor-help">
          <Meter
            render={(props) => <div {...props} role="meter" />}
            className="account-meter w-full"
            color={color}
            size="md"
            minValue={0}
            maxValue={100}
	            value={balanceOnly ? 0 : Math.round(ratio * 100)}
	            aria-label={label}
	            valueLabel={valueLabel}
	          >
	            <Meter.Output className="flex w-full items-baseline justify-between text-caption">
	              <span className="text-body font-semibold leading-5 text-foreground tabular-nums">
	                {quota.exceeded ? <span className="mr-1.5 text-(--danger-ink)">{exceededLabel}</span> : <span className="mr-1.5 text-caption font-normal text-muted">{remainingLabel}</span>}
	                {remaining}
	                <span className="ml-1 text-caption font-normal text-muted">{unit}</span>
	              </span>
	              {balanceOnly ? null : <span className="mono text-muted">{used} · {Math.round(ratio * 100)}%</span>}
	            </Meter.Output>
	            {balanceOnly ? null : (
	              <Meter.Track>
	                <Meter.Fill />
	              </Meter.Track>
	            )}
	          </Meter>
        </div>
      </Tooltip.Trigger>
      <Tooltip.Content>
        <div className="space-y-0.5">
	          {balanceOnly ? null : <div>{usedLabel} {used} {unit}</div>}
	          <div>{remainingLabel} {remaining} {unit}</div>
          {extra.map((line) => <div key={line}>{line}</div>)}
        </div>
      </Tooltip.Content>
    </Tooltip>
  )
}
