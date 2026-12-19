/** Daily (and optional weekday) availability window — mirrors internal/accounts/schedule.go. */

export type AvailabilitySchedule = {
  start?: string
  end?: string
  timezone?: string
  /** Comma-separated Go weekdays 0=Sun … 6=Sat; empty = every day. */
  days?: string
}

type CivilParts = {
  year: number
  month: number
  day: number
  hour: number
  minute: number
  weekday: number
}

const WEEKDAY: Record<string, number> = {
  Sun: 0, Mon: 1, Tue: 2, Wed: 3, Thu: 4, Fri: 5, Sat: 6,
}

export function parseHHMMMinutes(value: string): number | null {
  const match = value.trim().match(/^(\d{2}):(\d{2})$/)
  if (!match) return null
  const hour = Number(match[1])
  const minute = Number(match[2])
  if (!Number.isInteger(hour) || !Number.isInteger(minute) || hour > 23 || minute > 59) return null
  return hour * 60 + minute
}

function dayAllowed(days: string | undefined, weekday: number): boolean {
  const raw = (days || '').trim()
  if (!raw) return true
  const want = String(weekday)
  for (const part of raw.split(',')) {
    if (part.trim() === want) return true
  }
  return false
}

export function scheduleNowParts(timezone: string | undefined, now: Date): CivilParts {
  const zone = (timezone || '').trim()
  if (!zone) {
    return {
      year: now.getFullYear(),
      month: now.getMonth() + 1,
      day: now.getDate(),
      hour: now.getHours(),
      minute: now.getMinutes(),
      weekday: now.getDay(),
    }
  }
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: zone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
    weekday: 'short',
  }).formatToParts(now)
  const get = (type: Intl.DateTimeFormatPartTypes) => parts.find((p) => p.type === type)?.value || ''
  return {
    year: Number(get('year')),
    month: Number(get('month')),
    day: Number(get('day')),
    hour: Number(get('hour')),
    minute: Number(get('minute')),
    weekday: WEEKDAY[get('weekday')] ?? now.getDay(),
  }
}

/** Convert a civil wall time in `timezone` (empty = local) to a Date. */
export function zonedCivilToDate(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute: number,
  timezone: string | undefined,
): Date {
  const zone = (timezone || '').trim()
  if (!zone) return new Date(year, month - 1, day, hour, minute, 0, 0)

  // Seed as if the civil fields were UTC, then correct by the zone offset.
  let utc = Date.UTC(year, month - 1, day, hour, minute, 0)
  for (let i = 0; i < 4; i++) {
    const got = scheduleNowParts(zone, new Date(utc))
    const wantMin = (((year * 12 + month) * 31 + day) * 24 + hour) * 60 + minute
    const gotMin = (((got.year * 12 + got.month) * 31 + got.day) * 24 + got.hour) * 60 + got.minute
    const delta = wantMin - gotMin
    if (delta === 0) break
    utc += delta * 60 * 1000
  }
  return new Date(utc)
}

function addCivilDays(year: number, month: number, day: number, add: number) {
  const utc = new Date(Date.UTC(year, month - 1, day + add))
  return { year: utc.getUTCFullYear(), month: utc.getUTCMonth() + 1, day: utc.getUTCDate() }
}

export function scheduleAvailableAt(schedule: AvailabilitySchedule, now: Date = new Date()): boolean {
  const local = scheduleNowParts(schedule.timezone, now)
  const start = (schedule.start || '').trim()
  const end = (schedule.end || '').trim()
  if (!start && !end) return dayAllowed(schedule.days, local.weekday)
  if (!start || !end) return true
  const sm = parseHHMMMinutes(start)
  const em = parseHHMMMinutes(end)
  if (sm == null || em == null) return true
  if (sm === em) return dayAllowed(schedule.days, local.weekday)
  const cur = local.hour * 60 + local.minute
  if (sm < em) {
    return dayAllowed(schedule.days, local.weekday) && cur >= sm && cur < em
  }
  // Overnight: evening uses today's weekday; early morning continues yesterday's shift.
  if (cur >= sm) return dayAllowed(schedule.days, local.weekday)
  if (cur < em) {
    const yesterday = addCivilDays(local.year, local.month, local.day, -1)
    const yOpen = zonedCivilToDate(yesterday.year, yesterday.month, yesterday.day, 12, 0, schedule.timezone)
    return dayAllowed(schedule.days, scheduleNowParts(schedule.timezone, yOpen).weekday)
  }
  return false
}

/** Next open instant, or null when already open / always-on. */
export function scheduleNextOpen(schedule: AvailabilitySchedule, now: Date = new Date()): Date | null {
  if (scheduleAvailableAt(schedule, now)) return null
  const local = scheduleNowParts(schedule.timezone, now)
  const start = (schedule.start || '').trim()
  let sm = 0
  if (start) {
    const parsed = parseHHMMMinutes(start)
    if (parsed == null) return null
    sm = parsed
  }
  for (let day = 0; day < 8; day++) {
    const candidate = addCivilDays(local.year, local.month, local.day, day)
    const open = zonedCivilToDate(
      candidate.year,
      candidate.month,
      candidate.day,
      Math.floor(sm / 60),
      sm % 60,
      schedule.timezone,
    )
    const weekday = scheduleNowParts(schedule.timezone, open).weekday
    if (!dayAllowed(schedule.days, weekday)) continue
    if (open.getTime() <= now.getTime()) continue
    return open
  }
  return null
}

export function accountSchedule(account: {
  available_start?: string
  available_end?: string
  available_timezone?: string
  available_days?: string
}): AvailabilitySchedule {
  return {
    start: account.available_start,
    end: account.available_end,
    timezone: account.available_timezone,
    days: account.available_days,
  }
}

/** True when the account has any schedule restriction and is currently closed. */
export function accountScheduleClosed(account: {
  available_start?: string
  available_end?: string
  available_timezone?: string
  available_days?: string
}, now: Date = new Date()): boolean {
  const schedule = accountSchedule(account)
  const hasWindow = Boolean((schedule.start || '').trim() && (schedule.end || '').trim())
  const hasDays = Boolean((schedule.days || '').trim())
  if (!hasWindow && !hasDays) return false
  return !scheduleAvailableAt(schedule, now)
}
