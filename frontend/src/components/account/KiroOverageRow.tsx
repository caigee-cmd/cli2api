import { Button } from '@heroui/react'
import type { AccountQuota } from '@/api/types'
import { CompactSwitch } from '@/components/ui/CompactSwitch'

type Translate = (key: string, vars?: Record<string, string | number>) => string

type Props = {
  quota?: AccountQuota
  writable: boolean
  pulling: boolean
  switching: boolean
  t: Translate
  onPull: () => void
  onToggle: (enabled: boolean) => void
}

function money(value: number | undefined, digits: number) {
  const amount = value ?? 0
  if (!Number.isFinite(amount)) return '—'
  return `$${amount.toFixed(digits)}`
}

function overageCapable(quota: AccountQuota | undefined) {
  const capability = quota?.overage_capability?.trim().toUpperCase() ?? ''
  return capability === '' || capability === 'OVERAGE_CAPABLE'
}

export function KiroOverageRow({ quota, writable, pulling, switching, t, onPull, onToggle }: Props) {
  const status = quota?.overage_status?.trim().toUpperCase() ?? ''
  const capable = overageCapable(quota)
  const enabled = status === 'ENABLED'
  const statusText = status === 'ENABLED'
    ? t('overageEnabled')
    : status === 'DISABLED'
      ? t('overageDisabled')
      : t('overageUnknown')
  const hasFigures = (quota?.overage_cap ?? 0) > 0 || (quota?.overage_rate ?? 0) > 0 || (quota?.overage_current ?? 0) > 0
  const busy = pulling || switching

  return (
    <section className="mt-1.5 rounded-lg bg-surface-secondary px-2.5 py-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-caption font-medium text-foreground/80">{t('overageTitle')}</span>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="secondary" isPending={pulling} isDisabled={switching} onPress={onPull}>
            {t('overagePull')}
          </Button>
          <CompactSwitch
            isSelected={enabled}
            isDisabled={!capable || !writable || busy}
            ariaLabel={t('overageTitle')}
            onChange={onToggle}
          />
        </div>
      </div>
      <p className="mt-1 text-caption leading-4 text-muted">{statusText}</p>
      {hasFigures ? (
        <p className="mono mt-1 text-caption leading-4 text-foreground/70">
          {t('overageFigures', {
            cap: money(quota?.overage_cap, 2),
            rate: money(quota?.overage_rate, 4),
            current: money(quota?.overage_current, 4),
          })}
        </p>
      ) : null}
      {!capable ? (
        <p className="mt-1 text-caption leading-4 text-danger">{t('overageNotCapable')}</p>
      ) : !writable ? (
        <p className="mt-1 text-caption leading-4 text-muted">{t('overageReadOnly')}</p>
      ) : (
        <p className="mt-1 text-caption leading-4 text-muted">{t('overageHint')}</p>
      )}
    </section>
  )
}
