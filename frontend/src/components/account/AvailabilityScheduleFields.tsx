import { Button, Description, Input, Label } from '@heroui/react'
import { CompactSwitch } from '@/components/ui/CompactSwitch'
import { FormRow } from '@/components/ui/FormRow'

export type AvailabilityScheduleDraft = {
  alwaysOn: boolean
  start: string
  end: string
  timezone: string
  /** Selected Go weekdays 0–6; empty means every day. */
  days: number[]
}

type Translate = (key: string, vars?: Record<string, string | number>) => string

const WEEKDAYS: Array<{ id: number; labelKey: string }> = [
  { id: 0, labelKey: 'weekdaySun' },
  { id: 1, labelKey: 'weekdayMon' },
  { id: 2, labelKey: 'weekdayTue' },
  { id: 3, labelKey: 'weekdayWed' },
  { id: 4, labelKey: 'weekdayThu' },
  { id: 5, labelKey: 'weekdayFri' },
  { id: 6, labelKey: 'weekdaySat' },
]

export function emptyAvailabilitySchedule(): AvailabilityScheduleDraft {
  return { alwaysOn: true, start: '09:00', end: '18:00', timezone: '', days: [] }
}

export function draftFromAccount(account?: {
  available_start?: string
  available_end?: string
  available_timezone?: string
  available_days?: string
} | null): AvailabilityScheduleDraft {
  const start = account?.available_start || ''
  const end = account?.available_end || ''
  const alwaysOn = !(start && end)
  return {
    alwaysOn,
    start: start || '09:00',
    end: end || '18:00',
    timezone: account?.available_timezone || '',
    days: parseDaysCSV(account?.available_days || ''),
  }
}

export function parseDaysCSV(raw: string): number[] {
  const out: number[] = []
  for (const part of raw.split(',')) {
    const trimmed = part.trim()
    if (!trimmed) continue
    const n = Number(trimmed)
    if (Number.isInteger(n) && n >= 0 && n <= 6 && !out.includes(n)) out.push(n)
  }
  return out.sort((a, b) => a - b)
}

export function daysToCSV(days: number[]): string {
  if (!days.length || days.length === 7) return ''
  return [...days].sort((a, b) => a - b).join(',')
}

export function toHHMM(value: string) {
  const match = value.trim().match(/^(\d{2}):(\d{2})/)
  return match ? `${match[1]}:${match[2]}` : value.trim()
}

export function schedulePayload(draft: AvailabilityScheduleDraft): {
  available_start: string
  available_end: string
  available_timezone: string
  available_days: string
} {
  if (draft.alwaysOn) {
    return {
      available_start: '',
      available_end: '',
      available_timezone: draft.timezone.trim(),
      available_days: daysToCSV(draft.days),
    }
  }
  return {
    available_start: toHHMM(draft.start),
    available_end: toHHMM(draft.end),
    available_timezone: draft.timezone.trim(),
    available_days: daysToCSV(draft.days),
  }
}

export function validateSchedule(draft: AvailabilityScheduleDraft, t: Translate): string {
  if (!draft.alwaysOn) {
    const start = toHHMM(draft.start)
    const end = toHHMM(draft.end)
    if (!/^\d{2}:\d{2}$/.test(start) || !/^\d{2}:\d{2}$/.test(end)) {
      return t('availableWindowInvalid')
    }
  }
  return ''
}

type Props = {
  value: AvailabilityScheduleDraft
  onChange: (next: AvailabilityScheduleDraft) => void
  t: Translate
  disabled?: boolean
  compact?: boolean
}

export function AvailabilityScheduleFields({ value, onChange, t, disabled, compact }: Props) {
  function toggleDay(day: number) {
    // Empty days means every weekday. First click narrows to the other six
    // (deselect this one) or, if already restricted, toggles membership.
    let days: number[]
    if (value.days.length === 0) {
      days = [0, 1, 2, 3, 4, 5, 6].filter((d) => d !== day)
    } else if (value.days.includes(day)) {
      days = value.days.filter((d) => d !== day)
    } else {
      days = [...value.days, day].sort((a, b) => a - b)
    }
    if (days.length === 0 || days.length === 7) days = []
    onChange({ ...value, days })
  }

  return (
    <div className={compact ? 'space-y-3' : 'space-y-4'}>
      <FormRow label={t('availableAlways')} hint={t('availableAlwaysHint')}>
        <CompactSwitch
          isSelected={value.alwaysOn}
          isDisabled={disabled}
          ariaLabel={t('availableAlways')}
          onChange={(alwaysOn) => onChange({ ...value, alwaysOn })}
        />
      </FormRow>
      {!value.alwaysOn ? (
        <div className="grid gap-4 sm:grid-cols-2">
          <FormRow label={t('availableStart')} hint={t('availableWindowHint')}>
            <Input
              type="time"
              value={value.start}
              onChange={(event) => onChange({ ...value, start: event.target.value })}
              aria-label={t('availableStart')}
              disabled={disabled}
            />
          </FormRow>
          <FormRow label={t('availableEnd')}>
            <Input
              type="time"
              value={value.end}
              onChange={(event) => onChange({ ...value, end: event.target.value })}
              aria-label={t('availableEnd')}
              disabled={disabled}
            />
          </FormRow>
        </div>
      ) : null}
      <FormRow label={t('availableTimezone')} hint={t('availableTimezoneHint')}>
        <Input
          value={value.timezone}
          onChange={(event) => onChange({ ...value, timezone: event.target.value })}
          placeholder={t('availableTimezonePh')}
          aria-label={t('availableTimezone')}
          disabled={disabled}
        />
      </FormRow>
      <div className="space-y-1.5">
        <Label className="text-body font-medium text-muted">{t('availableDays')}</Label>
        <Description className="text-caption leading-5 text-muted">{t('availableDaysHint')}</Description>
        <div className="flex flex-wrap gap-1.5 pt-1">
          {WEEKDAYS.map(({ id, labelKey }) => {
            const everyDay = value.days.length === 0
            const active = everyDay || value.days.includes(id)
            return (
              <Button
                key={id}
                size="sm"
                variant={active ? 'secondary' : 'ghost'}
                isDisabled={disabled}
                aria-pressed={active}
                className={everyDay ? 'opacity-80' : undefined}
                onPress={() => toggleDay(id)}
              >
                {t(labelKey)}
              </Button>
            )
          })}
        </div>
        {value.days.length > 0 ? (
          <button
            type="button"
            className="text-caption font-medium text-muted hover:text-foreground"
            disabled={disabled}
            onClick={() => onChange({ ...value, days: [] })}
          >
            {t('availableDaysClear')}
          </button>
        ) : null}
      </div>
    </div>
  )
}
