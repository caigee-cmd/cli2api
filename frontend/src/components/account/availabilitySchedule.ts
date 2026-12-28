export type AvailabilityScheduleDraft = {
  alwaysOn: boolean
  start: string
  end: string
  timezone: string
  /** Selected Go weekdays 0–6; empty means every day. */
  days: number[]
}

type Translate = (key: string, vars?: Record<string, string | number>) => string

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
