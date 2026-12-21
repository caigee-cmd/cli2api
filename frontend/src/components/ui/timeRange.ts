import { getLocalTimeZone, parseAbsoluteToLocal, toCalendarDateTime, type DateValue } from '@internationalized/date'

export type DateRangeValue = { start: DateValue; end: DateValue }

/** Last N hours as a local CalendarDateTime range; avoids an empty custom window. */
export function defaultRangeValue(hours = 1): DateRangeValue {
  const end = new Date()
  const start = new Date(end.getTime() - hours * 3600 * 1000)
  return {
    start: toCalendarDateTime(parseAbsoluteToLocal(start.toISOString())),
    end: toCalendarDateTime(parseAbsoluteToLocal(end.toISOString())),
  }
}

/** DateValue (local wall time) → ISO instant; endOfMinute rounds the end up to :59.999. */
export function dateValueToISO(value: DateValue | null | undefined, endOfMinute = false) {
  if (!value) return undefined
  const date = value.toDate(getLocalTimeZone())
  if (!Number.isFinite(date.getTime())) return undefined
  if (endOfMinute) date.setSeconds(59, 999)
  return date.toISOString()
}

/** ISO instant → local CalendarDateTime for the picker; null when unparsable. */
export function isoToDateValue(iso: string | null | undefined): DateValue | null {
  if (!iso) return null
  const ms = Date.parse(iso)
  if (!Number.isFinite(ms)) return null
  try {
    return toCalendarDateTime(parseAbsoluteToLocal(new Date(ms).toISOString()))
  } catch {
    return null
  }
}
